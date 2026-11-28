package backend

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"
)

var (
	errResetUnavailable = errors.New("password recovery is unavailable")
	errInvalidResetCode = errors.New("password recovery code is invalid or expired")
)

type PasswordResetSender func(ctx context.Context, recipient, code string) error

func (s *Store) startPasswordReset(ctx context.Context, email string) (string, error) {
	return InTx(ctx, s, func(tx *sql.Tx) (string, error) {
		var account string
		err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE email = $1 AND email <> '' FOR UPDATE`, email).Scan(&account)
		if IsMissing(err) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		var recent bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM password_resets WHERE account_id = $1
			AND created_at > statement_timestamp() - INTERVAL '1 minute')`, account).Scan(&recent)
		if err != nil || recent {
			return "", err
		}
		var random [32]byte
		rand.Read(random[:])
		hash := sha256.Sum256(random[:])
		_, err = tx.ExecContext(ctx, `INSERT INTO password_resets (token_hash, account_id, expires_at)
			VALUES ($1, $2, statement_timestamp() + INTERVAL '20 minutes')`, hash[:], account)
		return base64.RawURLEncoding.EncodeToString(random[:]), err
	})
}

func (s *Store) resetPassword(ctx context.Context, code, password string) error {
	if !validPassword(password) {
		return ErrInvalid
	}
	hash, ok := tokenHash(strings.TrimSpace(code))
	if !ok {
		return errInvalidResetCode
	}
	var account string
	err := s.db.QueryRowContext(ctx, `SELECT account_id FROM password_resets
		WHERE token_hash = $1 AND expires_at > statement_timestamp()`, hash[:]).Scan(&account)
	if IsMissing(err) {
		return errInvalidResetCode
	}
	if err != nil {
		return err
	}
	record, err := s.passwordRecord(ctx, password)
	if err != nil {
		return err
	}
	_, err = InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := lockAccounts(ctx, tx, account); err != nil {
			if errors.Is(err, ErrNotFound) {
				return struct{}{}, errInvalidResetCode
			}
			return struct{}{}, err
		}
		var owner string
		err := tx.QueryRowContext(ctx, `SELECT account_id FROM password_resets
			WHERE token_hash = $1 AND account_id = $2 AND expires_at > statement_timestamp() FOR UPDATE`, hash[:], account).Scan(&owner)
		if IsMissing(err) {
			return struct{}{}, errInvalidResetCode
		}
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, replacePassword(ctx, tx, account, record)
	})
	return err
}

func replacePassword(ctx context.Context, tx *sql.Tx, account string, record []byte) error {
	if _, err := tx.ExecContext(ctx, `UPDATE accounts SET password_hash = $1, operator_password_failures = 0,
		operator_password_window = NULL, operator_password_lock = NULL WHERE id = $2`, record, account); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM password_resets WHERE account_id = $1`, account); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE auth_sessions SET revoked_at = statement_timestamp()
		WHERE account_id = $1 AND revoked_at IS NULL`, account)
	return err
}

func (a *API) registerPasswordResetRoutes() {
	a.handle("POST /v1/accounts/password-reset/requests", a.rateAuth(func(w http.ResponseWriter, r *http.Request) error {
		if a.resetSender == nil {
			return errResetUnavailable
		}
		var input struct {
			Email string `json:"email"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		if address, valid := normalizeEmail(input.Email); valid {
			select {
			case a.resetRequests <- address:
			default:
				return errRateLimited
			}
		}
		return emptyResponse(w, nil)
	}))
	a.handle("POST /v1/accounts/password-reset", a.rateAuth(func(w http.ResponseWriter, r *http.Request) error {
		var input struct {
			Code     string `json:"code"`
			Password string `json:"password"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		return emptyResponse(w, a.store.resetPassword(r.Context(), input.Code, input.Password))
	}))
}

// RunAuthMaintenance delivers email off the request path and reaps expired
// grants in bounded batches. Verification has its own delivery worker.
func (a *API) RunAuthMaintenance(ctx context.Context) {
	if a.emailVerificationSender != nil {
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			a.runEmailVerificationDelivery(ctx)
		}()
		defer func() { <-stopped }()
	}

	cleanup := time.NewTicker(time.Minute)
	defer cleanup.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case address := <-a.resetRequests:
			a.deliverPasswordReset(ctx, address)
		case <-cleanup.C:
			work, cancel := context.WithTimeout(ctx, time.Second)
			_, err := a.store.db.ExecContext(work, `DELETE FROM password_resets WHERE token_hash IN (
				SELECT token_hash FROM password_resets WHERE expires_at <= statement_timestamp()
				ORDER BY expires_at, token_hash LIMIT 1000 FOR UPDATE SKIP LOCKED)`)
			err = errors.Join(err, a.store.pruneEmailVerification(work), a.store.pruneOperatorInvitations(work),
				a.store.pruneChatPresence(work), a.store.pruneAccountDeletionReceipts(work), a.store.pruneRealtimeStreams(work),
				a.store.pruneOnlineNotifications(work), a.store.pruneChatLive(work), a.store.pruneRealtimeDisconnects(work))
			cancel()
			if err != nil && ctx.Err() == nil {
				a.logger.Warn("Expired authentication grants could not be cleaned up", "error", err)
			}
		}
	}
}

func (a *API) deliverPasswordReset(ctx context.Context, address string) {
	work, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	code, err := a.store.startPasswordReset(work, address)
	if err != nil {
		a.logger.Warn("Could not prepare password reset")
		return
	}
	if code != "" && a.resetSender(work, address, code) != nil {
		a.logger.Warn("Could not deliver password reset")
	}
}
