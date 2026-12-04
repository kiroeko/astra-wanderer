package backend

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"net/http"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

var errGuestAuthUnavailable = &HTTPError{
	Status: http.StatusServiceUnavailable, Code: "guest_auth_unavailable", Message: "guest login is disabled on this host",
}

func (s *Store) guestSession(ctx context.Context, key, displayName string) (Session, error) {
	hash, ok := tokenHash(key)
	displayName = strings.TrimSpace(displayName)
	if !ok || displayName != "" && !validName(displayName) {
		return Session{}, ErrInvalid
	}
	return InTx(ctx, s, func(tx *sql.Tx) (Session, error) {
		if displayName != "" {
			_, err := tx.ExecContext(ctx, `INSERT INTO accounts(id, email, display_name, password_hash, guest_key_hash)
				VALUES ($1, '', $2, ''::bytea, $3) ON CONFLICT (guest_key_hash) DO NOTHING`, rand.Text(), displayName, hash[:])
			if err != nil {
				return Session{}, DuplicateRecord(err)
			}
		}
		var account Account
		err := tx.QueryRowContext(ctx, `SELECT id, display_name, role, guest FROM accounts
			WHERE guest_key_hash = $1 AND guest AND deletion_requested_at IS NULL
			AND (banned_until IS NULL OR banned_until <= statement_timestamp()) FOR UPDATE`,
			hash[:]).Scan(&account.ID, &account.DisplayName, &account.Role, &account.Guest)
		if IsMissing(err) {
			return Session{}, ErrUnauthorized
		}
		if err != nil {
			return Session{}, err
		}
		return issueSession(ctx, tx, Identity{Account: account, SessionID: rand.Text(), Scope: "game"}, "")
	})
}

func (s *Store) upgradeGuest(ctx context.Context, user Identity, key, username, email, password string) (Account, error) {
	hash, validKey := tokenHash(key)
	username, validUsername := identity.NormalizeUsername(username)
	email, validEmail := identity.NormalizeOptionalEmail(email)
	if !validKey || !validUsername || !validEmail || !validPassword(password) {
		return Account{}, ErrInvalid
	}
	return InTx(ctx, s, func(tx *sql.Tx) (Account, error) {
		var account Account
		var guestHash, passwordHash []byte
		err := tx.QueryRowContext(ctx, `SELECT id, email, username, display_name, role, guest, profile_revision::text, guest_key_hash, password_hash
			FROM accounts WHERE id = $1 AND deletion_requested_at IS NULL
			AND (banned_until IS NULL OR banned_until <= statement_timestamp()) FOR UPDATE`, user.ID).
			Scan(&account.ID, &account.Email, &account.Username, &account.DisplayName, &account.Role, &account.Guest, &account.ProfileRevision,
				&guestHash, &passwordHash)
		if IsMissing(err) {
			return Account{}, ErrUnauthorized
		}
		if err != nil {
			return Account{}, err
		}
		if err := lockGameSession(ctx, tx, user); err != nil {
			return Account{}, err
		}
		if account.Role != Player || subtle.ConstantTimeCompare(guestHash, hash[:]) != 1 {
			return Account{}, ErrForbidden
		}
		if !account.Guest {
			if account.Username != username || account.Email != email {
				return Account{}, ErrConflict
			}
			matches, err := s.passwords.Matches(ctx, password, passwordHash)
			if err != nil {
				return Account{}, err
			}
			if !matches {
				return Account{}, ErrConflict
			}
			return account, nil
		}
		record, err := s.passwords.Record(ctx, password)
		if err != nil {
			return Account{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE accounts SET username = $2, email = $3, password_hash = $4 WHERE id = $1`,
			user.ID, username, email, record); err != nil {
			return Account{}, DuplicateRecord(err)
		}
		// Keep this session and the account ID so a client can upgrade while in a room.
		// The retained digest prevents the old key from creating another account.
		if _, err := tx.ExecContext(ctx, `UPDATE auth_sessions SET revoked_at = statement_timestamp()
			WHERE account_id = $1 AND id <> $2 AND scope = 'game' AND revoked_at IS NULL`, user.ID, user.SessionID); err != nil {
			return Account{}, err
		}
		account.Username, account.Email, account.Guest = username, email, false
		return account, nil
	})
}

func (a *API) registerGuestRoutes() {
	a.handle("POST /v1/sessions/guest", a.rateAuth(func(w http.ResponseWriter, r *http.Request) error {
		if !a.guestAuthEnabled {
			return errGuestAuthUnavailable
		}
		var input struct {
			GuestKey    string `json:"guest_key"`
			DisplayName string `json:"display_name"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		session, err := runSessionREST(a, r.Context(), "sessions.guest", OperationCaller{}, DisplayNameHookInput{input.DisplayName},
			func(ctx context.Context, projected DisplayNameHookInput) (Session, error) {
				return a.store.guestSession(ctx, input.GuestKey, projected.DisplayName)
			})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, session)
		return nil
	}))
	a.handle("POST /v1/accounts/guest/upgrade", a.rateAuth(func(w http.ResponseWriter, r *http.Request) error {
		user, err := a.authenticate(r, "game")
		if err != nil {
			return err
		}
		var input struct {
			GuestKey string `json:"guest_key"`
			Username string `json:"username"`
			Email    string `json:"email"`
			Password string `json:"password"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		account, err := runAccountREST(a, r.Context(), "accounts.guest_upgrade", gameOperationCaller(user), EmptyOperationInput{},
			func(ctx context.Context, _ EmptyOperationInput) (Account, error) {
				return a.store.upgradeGuest(ctx, user, input.GuestKey, input.Username, input.Email, input.Password)
			})
		return Respond(w, account, err)
	}))
}
