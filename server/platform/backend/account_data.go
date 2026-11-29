package backend

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
)

type AccountPurgeGameData func(context.Context, *sql.Tx, string) error

type accountDataProof struct {
	Password string `json:"password"`
	GuestKey string `json:"guest_key"`
}

type accountDataAuthorization struct {
	identity Identity
	access   [32]byte
	record   []byte
	guest    bool
}

var errAccountProofRejected = &HTTPError{Status: http.StatusForbidden, Code: "account_proof_rejected", Message: "account credential did not match"}
var errAccountExportTooLarge = &HTTPError{Status: http.StatusRequestEntityTooLarge, Code: "account_export_too_large", Message: "account export exceeds the document budget"}

func (a *API) accountDataAuthorization(r *http.Request, user Identity, input accountDataProof) (accountDataAuthorization, error) {
	if (input.Password == "") == (input.GuestKey == "") {
		return accountDataAuthorization{}, ErrInvalid
	}
	if user.Role != Player {
		return accountDataAuthorization{}, ErrForbidden
	}
	_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	access, ok := tokenHash(token)
	if !ok {
		return accountDataAuthorization{}, ErrUnauthorized
	}
	auth := accountDataAuthorization{identity: user, access: access}
	err := a.store.db.QueryRowContext(r.Context(), `SELECT guest, CASE WHEN guest THEN guest_key_hash ELSE password_hash END
		FROM accounts WHERE id = $1 AND role = 'player' AND deletion_requested_at IS NULL`, user.ID).Scan(&auth.guest, &auth.record)
	if IsMissing(err) {
		return accountDataAuthorization{}, ErrUnauthorized
	}
	if err != nil {
		return accountDataAuthorization{}, err
	}
	var matches bool
	if auth.guest {
		digest, valid := tokenHash(input.GuestKey)
		matches = valid && subtle.ConstantTimeCompare(digest[:], auth.record) == 1
	} else if validPassword(input.Password) {
		matches, err = a.store.passwords.Matches(r.Context(), input.Password, auth.record)
	}
	if err != nil {
		return accountDataAuthorization{}, err
	}
	if !matches {
		return accountDataAuthorization{}, errAccountProofRejected
	}
	return auth, nil
}

// Recheck the exact credential and access token after expensive password
// verification, either in the export snapshot or under the account lock.
func (p accountDataAuthorization) check(ctx context.Context, tx *sql.Tx, lock bool) error {
	credential := `SELECT id FROM accounts WHERE id = $1 AND role = 'player' AND deletion_requested_at IS NULL
		AND guest = $2 AND (CASE WHEN guest THEN guest_key_hash ELSE password_hash END) = $3
		AND (banned_until IS NULL OR banned_until <= statement_timestamp())`
	session := `SELECT id FROM auth_sessions WHERE id = $1 AND account_id = $2 AND access_hash = $3
		AND scope = 'game' AND revoked_at IS NULL AND access_expires > statement_timestamp()`
	if lock {
		credential += ` FOR UPDATE`
		session += ` FOR UPDATE`
	}
	var id string
	if err := tx.QueryRowContext(ctx, credential, p.identity.ID, p.guest, p.record).Scan(&id); err != nil {
		if IsMissing(err) {
			return errAccountProofRejected
		}
		return err
	}
	err := tx.QueryRowContext(ctx, session, p.identity.SessionID, p.identity.ID, p.access[:]).Scan(&id)
	if IsMissing(err) {
		return ErrUnauthorized
	}
	return err
}

type AccountDeletionStatus struct {
	State       string     `json:"state"`
	RequestedAt time.Time  `json:"requested_at"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

func (s *Store) requestAccountDeletion(ctx context.Context, proof accountDataAuthorization, receipt [32]byte) (AccountDeletionStatus, error) {
	return InTx(ctx, s, func(tx *sql.Tx) (AccountDeletionStatus, error) {
		if err := proof.check(ctx, tx, true); err != nil {
			return AccountDeletionStatus{}, err
		}
		return enqueueAccountDeletion(ctx, tx, proof.identity.ID, receipt)
	})
}

// The caller verifies authorization and locks the account before enqueueing.
func enqueueAccountDeletion(ctx context.Context, tx *sql.Tx, account string, receipt [32]byte) (AccountDeletionStatus, error) {
	status := AccountDeletionStatus{State: "pending"}
	if err := tx.QueryRowContext(ctx, `INSERT INTO account_deletions (account_id, request_hash) VALUES ($1, $2)
		RETURNING requested_at`, account, receipt[:]).Scan(&status.RequestedAt); err != nil {
		return AccountDeletionStatus{}, DuplicateRecord(err)
	}
	// Remove login identities in the same commit as the deletion request.
	// Clearing the hash also fences a password login already in progress.
	if _, err := tx.ExecContext(ctx, `UPDATE accounts SET deletion_requested_at = $2, email = '', username = '',
		password_hash = ''::bytea, guest_key_hash = NULL, display_name = '已注销玩家' WHERE id = $1`, account, status.RequestedAt); err != nil {
		return AccountDeletionStatus{}, err
	}
	if err := execDeletionQueries(ctx, tx, []string{
		`DELETE FROM platform_identities WHERE account_id = $1`,
		`DELETE FROM password_resets WHERE account_id = $1`,
		`UPDATE auth_sessions SET revoked_at = statement_timestamp() WHERE account_id = $1 AND revoked_at IS NULL`,
		`DELETE FROM account_presence WHERE account_id = $1`,
	}, account); err != nil {
		return AccountDeletionStatus{}, err
	}
	return status, markLive(ctx, tx, inbox.Topic(account))
}

const visibleAccountDeletion = `SELECT requested_at, completed_at FROM account_deletions
	WHERE (completed_at IS NULL OR completed_at > statement_timestamp() - INTERVAL '30 days')`

func (s *Store) accountDeletion(ctx context.Context, receipt [32]byte) (AccountDeletionStatus, error) {
	return scanAccountDeletion(s.db.QueryRowContext(ctx, visibleAccountDeletion+` AND request_hash = $1`, receipt[:]))
}

func scanAccountDeletion(row rowScanner) (AccountDeletionStatus, error) {
	status := AccountDeletionStatus{State: "pending"}
	err := row.Scan(&status.RequestedAt, &status.CompletedAt)
	if IsMissing(err) {
		return AccountDeletionStatus{}, ErrNotFound
	}
	if status.CompletedAt != nil {
		status.State = "complete"
	}
	return status, err
}

func (a *API) registerAccountDataRoutes() {
	const account = "/v1/accounts/me"
	a.handle("POST "+account+"/export", a.rateAuth(func(w http.ResponseWriter, r *http.Request) error {
		user, err := a.authenticate(r, "game")
		if err != nil {
			return err
		}
		var input accountDataProof
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		select {
		case a.accountExports <- struct{}{}:
			defer func() { <-a.accountExports }()
		default:
			return errRateLimited
		}
		proof, err := a.accountDataAuthorization(r, user, input)
		if err != nil {
			return err
		}
		data, err := a.store.exportAccount(r.Context(), user.ID, a.exportGameData, func(ctx context.Context, tx *sql.Tx) error {
			return proof.check(ctx, tx, false)
		})
		if errors.Is(err, ErrAccountExportTooLarge) {
			return errAccountExportTooLarge
		}
		if err != nil {
			return err
		}
		return writeAccountExport(w, data)
	}))
	a.handle("DELETE "+account, a.rateAuth(func(w http.ResponseWriter, r *http.Request) error {
		user, err := a.authenticate(r, "game")
		if err != nil {
			return err
		}
		var input struct {
			accountDataProof
			ConfirmAccountID string `json:"confirm_account_id"`
			DeletionKey      string `json:"deletion_key"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		receipt, valid := tokenHash(input.DeletionKey)
		if !valid || input.ConfirmAccountID != user.ID {
			return ErrInvalid
		}
		proof, err := a.accountDataAuthorization(r, user, input.accountDataProof)
		if err != nil {
			return err
		}
		status, err := runGameREST(a, r, user, "accounts.delete", EmptyOperationInput{},
			func(ctx context.Context, _ EmptyOperationInput) (AccountDeletionStatus, error) {
				return a.store.requestAccountDeletion(ctx, proof, receipt)
			})
		if err != nil {
			return err
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusAccepted, status)
		return nil
	}))
	a.handle("GET /v1/account-deletions/current", a.rateAuth(func(w http.ResponseWriter, r *http.Request) error {
		scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
		receipt, valid := tokenHash(token)
		if !found || !strings.EqualFold(scheme, "Bearer") || !valid {
			return ErrNotFound
		}
		status, err := a.store.accountDeletion(r.Context(), receipt)
		w.Header().Set("Cache-Control", "no-store")
		return Respond(w, status, err)
	}))
}
