package backend

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"net/http"
	"strings"
	"time"
)

const (
	operatorPasswordAttempts = 5
	operatorPasswordWindow   = time.Minute
	operatorResetLifetime    = 30 * time.Minute
)

var errOperatorPasswordChange = &HTTPError{http.StatusForbidden, "operator_password_change_required", "an administrator issued a password reset"}

type operatorPasswordState struct {
	failures       int
	window, locked sql.NullTime
	changeRequired bool
}

func readOperatorPasswordState(ctx context.Context, tx *sql.Tx, account string) (operatorPasswordState, error) {
	var state operatorPasswordState
	err := tx.QueryRowContext(ctx, `SELECT a.operator_password_failures, a.operator_password_window, a.operator_password_lock,
		EXISTS (SELECT 1 FROM operator_password_resets r WHERE r.account_id = a.id) FROM accounts a WHERE a.id = $1`, account).Scan(
		&state.failures, &state.window, &state.locked, &state.changeRequired)
	return state, err
}

// withOperatorPassword runs the expensive derivation before taking the row
// lock. All auth hosts then check the current credential and retry budget
// under that lock, including requests to start authenticator enrollment.
func withOperatorPassword[T any](ctx context.Context, s *Store, identifier, password string,
	authorize func(*sql.Tx, Account, []byte, time.Time) (T, error)) (T, error) {
	var zero T
	byUsername := !strings.ContainsRune(identifier, '@')
	normalize := normalizeEmail
	if byUsername {
		normalize = normalizeUsername
	}
	identifier, ok := normalize(identifier)
	if !ok || len(password) == 0 || len(password) > 256 {
		return zero, ErrUnauthorized
	}
	account, expected, allowed, err := s.readPasswordCredential(ctx, identifier, byUsername)
	if err != nil {
		return zero, err
	}
	matches, err := s.passwordMatches(ctx, password, expected)
	if err != nil {
		return zero, err
	}
	if !allowed || roleLevel(account.Role) < roleLevel(Moderator) {
		return zero, ErrUnauthorized
	}
	denied := false
	value, err := InTx(ctx, s, func(tx *sql.Tx) (T, error) {
		current, record, now, err := lockOperatorAccount(ctx, tx, account.ID)
		if err != nil {
			return zero, err
		}
		if subtle.ConstantTimeCompare(expected, record) != 1 {
			return zero, ErrUnauthorized
		}
		state, err := readOperatorPasswordState(ctx, tx, account.ID)
		if err != nil {
			return zero, err
		}
		if state.locked.Valid && now.Before(state.locked.Time) {
			if matches {
				return zero, errRateLimited
			}
			return zero, ErrUnauthorized
		}
		if !matches {
			denied = true
			return zero, state.recordFailure(ctx, tx, account.ID, now)
		}
		if state.changeRequired {
			return zero, errOperatorPasswordChange
		}
		if state.failures != 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE accounts SET operator_password_failures = 0,
				operator_password_window = NULL, operator_password_lock = NULL WHERE id = $1`, account.ID); err != nil {
				return zero, err
			}
		}
		return authorize(tx, current, record, now)
	})
	if denied && err == nil {
		err = ErrUnauthorized
	}
	return value, err
}

func (p operatorPasswordState) recordFailure(ctx context.Context, tx *sql.Tx, account string, now time.Time) error {
	failures, window := p.failures, p.window.Time
	if !now.Before(window) {
		failures, window = 0, now.Add(operatorPasswordWindow)
	}
	failures++
	var locked *time.Time
	if failures >= operatorPasswordAttempts {
		until := now.Add(operatorPasswordWindow)
		locked = &until
	}
	_, err := tx.ExecContext(ctx, `UPDATE accounts SET operator_password_failures = $1, operator_password_window = $2,
		operator_password_lock = $3 WHERE id = $4`, failures, window, locked, account)
	return err
}

type operatorPasswordReset struct {
	Code    string    `json:"code"`
	Expires time.Time `json:"expires_at"`
}

func (s *Store) issueOperatorPasswordReset(ctx context.Context, actor Identity, target string) (operatorPasswordReset, error) {
	if !ValidKey(target, 64) {
		return operatorPasswordReset{}, ErrInvalid
	}
	var raw [32]byte
	rand.Read(raw[:])
	hash := sha256.Sum256(raw[:])
	return InTx(ctx, s, func(tx *sql.Tx) (operatorPasswordReset, error) {
		if actor.Scope != "operator" || actor.Role != Admin {
			return operatorPasswordReset{}, ErrForbidden
		}
		if err := canManageAccount(ctx, tx, actor, target); err != nil {
			return operatorPasswordReset{}, err
		}
		var role Role
		var now time.Time
		if err := tx.QueryRowContext(ctx, `SELECT role, statement_timestamp() FROM accounts WHERE id = $1`, target).Scan(&role, &now); err != nil {
			return operatorPasswordReset{}, err
		}
		if roleLevel(role) < roleLevel(Moderator) {
			return operatorPasswordReset{}, ErrForbidden
		}
		expires := now.Add(operatorResetLifetime)
		if _, err := tx.ExecContext(ctx, `INSERT INTO operator_password_resets (account_id, token_hash, expires_at)
			VALUES ($1, $2, $3) ON CONFLICT (account_id) DO UPDATE SET token_hash = EXCLUDED.token_hash, expires_at = EXCLUDED.expires_at`, target, hash[:], expires); err != nil {
			return operatorPasswordReset{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE operator_factors SET challenge_hash = NULL, credential_hash = NULL, challenge_expires = NULL
			WHERE account_id = $1 AND enabled = FALSE`, target); err != nil {
			return operatorPasswordReset{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE auth_sessions SET revoked_at = statement_timestamp()
			WHERE account_id = $1 AND scope = 'operator' AND revoked_at IS NULL`, target); err != nil {
			return operatorPasswordReset{}, err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO audit_log (actor_id, action, target, outcome, details, completed_at)
			VALUES ($1, 'issue_operator_password_reset', $2, 'success', '{}'::jsonb, statement_timestamp())`, actor.ID, target)
		return operatorPasswordReset{Code: base64.RawURLEncoding.EncodeToString(raw[:]), Expires: expires}, err
	})
}

func (s *Store) redeemOperatorPasswordReset(ctx context.Context, code, password string) error {
	hash, ok := tokenHash(code)
	if !ok {
		return errInvalidResetCode
	}
	if !validPassword(password) {
		return ErrInvalid
	}
	var account string
	err := s.db.QueryRowContext(ctx, `SELECT account_id FROM operator_password_resets WHERE token_hash = $1 AND expires_at > statement_timestamp()`,
		hash[:]).Scan(&account)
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
		if _, _, _, err := lockOperatorAccount(ctx, tx, account); err != nil {
			return struct{}{}, err
		}
		result, err := tx.ExecContext(ctx, `DELETE FROM operator_password_resets
			WHERE account_id = $1 AND token_hash = $2 AND expires_at > statement_timestamp()`, account, hash[:])
		if err != nil {
			return struct{}{}, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return struct{}{}, err
		}
		if count != 1 {
			return struct{}{}, errInvalidResetCode
		}
		if err := replacePassword(ctx, tx, account, record); err != nil {
			return struct{}{}, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO audit_log (actor_id, action, target, outcome, details, completed_at)
			VALUES ($1, 'redeem_operator_password_reset', $2, 'success', '{}'::jsonb, statement_timestamp())`, account, account)
		return struct{}{}, err
	})
	return err
}

func (a *API) registerOperatorPasswordRoutes() {
	a.operator("POST /v1/admin/accounts/{account}/password-reset", "accounts.password", func(w http.ResponseWriter, r *http.Request, actor Identity) error {
		result, err := a.store.issueOperatorPasswordReset(r.Context(), actor, r.PathValue("account"))
		return Respond(w, result, err)
	})
	a.handle("POST /v1/admin/password-reset", a.rateAuth(func(w http.ResponseWriter, r *http.Request) error {
		var input struct {
			Code     string `json:"code"`
			Password string `json:"password"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		return emptyResponse(w, a.store.redeemOperatorPasswordReset(r.Context(), input.Code, input.Password))
	}))
}
