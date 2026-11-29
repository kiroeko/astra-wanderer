package identity

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
)

const (
	operatorPasswordAttempts = 5
	operatorPasswordWindow   = time.Minute
	operatorResetLifetime    = 30 * time.Minute
)

var (
	ErrOperatorPasswordChange = errors.New("an administrator issued a password reset")
	ErrOperatorPasswordLocked = errors.New("request limit reached")
	ErrOperatorPasswordTarget = errors.New("permission denied")
)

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

// WithOperatorPassword runs the expensive derivation before taking the row
// lock. All auth hosts then check the current credential and retry budget
// under that lock, including requests to start authenticator enrollment.
func WithOperatorPassword[T any](ctx context.Context, db *sql.DB, passwords *credentials.Passwords, identifier, password string,
	authorize func(*sql.Tx, Account, []byte, time.Time) (T, error)) (T, error) {
	var zero T
	byUsername := !strings.ContainsRune(identifier, '@')
	normalize := NormalizeEmail
	if byUsername {
		normalize = NormalizeUsername
	}
	identifier, ok := normalize(identifier)
	if !ok || len(password) == 0 || len(password) > 256 {
		return zero, ErrUnauthorized
	}
	account, expected, allowed, err := readPasswordCredential(ctx, db, identifier, byUsername)
	if err != nil {
		return zero, err
	}
	matches, err := passwords.Matches(ctx, password, expected)
	if err != nil {
		return zero, err
	}
	if !allowed || account.Role.Level() < Moderator.Level() {
		return zero, ErrUnauthorized
	}
	denied := false
	value, err := transact(ctx, db, func(tx *sql.Tx) (T, error) {
		current, record, now, err := LockOperatorAccount(ctx, tx, account.ID)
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
				return zero, ErrOperatorPasswordLocked
			}
			return zero, ErrUnauthorized
		}
		if !matches {
			denied = true
			return zero, state.recordFailure(ctx, tx, account.ID, now)
		}
		if state.changeRequired {
			return zero, ErrOperatorPasswordChange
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

func LockOperatorAccount(ctx context.Context, tx *sql.Tx, id string) (Account, []byte, time.Time, error) {
	var account Account
	var record []byte
	var now time.Time
	err := tx.QueryRowContext(ctx, `SELECT id, email, username, display_name, role, password_hash, statement_timestamp()
		FROM accounts WHERE id = $1 AND (banned_until IS NULL OR banned_until <= statement_timestamp()) FOR UPDATE`,
		id).Scan(&account.ID, &account.Email, &account.Username, &account.DisplayName, &account.Role, &record, &now)
	if errors.Is(err, sql.ErrNoRows) || err == nil && account.Role.Level() < Moderator.Level() {
		return Account{}, nil, time.Time{}, ErrUnauthorized
	}
	return account, record, now, err
}

type OperatorPasswordReset struct {
	Code    string    `json:"code"`
	Expires time.Time `json:"expires_at"`
}

// IssueOperatorPasswordReset stores the grant and revokes outstanding operator
// sessions. The caller has locked the authorized target in this transaction.
func IssueOperatorPasswordReset(ctx context.Context, tx *sql.Tx, target string) (OperatorPasswordReset, error) {
	code, hash := credentials.NewToken()
	var role Role
	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT role, statement_timestamp() FROM accounts WHERE id = $1`, target).Scan(&role, &now); err != nil {
		return OperatorPasswordReset{}, err
	}
	if role.Level() < Moderator.Level() {
		return OperatorPasswordReset{}, ErrOperatorPasswordTarget
	}
	expires := now.Add(operatorResetLifetime)
	if _, err := tx.ExecContext(ctx, `INSERT INTO operator_password_resets (account_id, token_hash, expires_at)
		VALUES ($1, $2, $3) ON CONFLICT (account_id) DO UPDATE SET token_hash = EXCLUDED.token_hash, expires_at = EXCLUDED.expires_at`, target, hash[:], expires); err != nil {
		return OperatorPasswordReset{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE operator_factors SET challenge_hash = NULL, credential_hash = NULL, challenge_expires = NULL
		WHERE account_id = $1 AND enabled = FALSE`, target); err != nil {
		return OperatorPasswordReset{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE auth_sessions SET revoked_at = statement_timestamp()
		WHERE account_id = $1 AND scope = 'operator' AND revoked_at IS NULL`, target); err != nil {
		return OperatorPasswordReset{}, err
	}
	return OperatorPasswordReset{Code: code, Expires: expires}, nil
}

// RedeemOperatorPasswordReset consumes the grant under its account lock.
// The caller may commit its audit effect in the same transaction.
func RedeemOperatorPasswordReset(ctx context.Context, db *sql.DB, passwords *credentials.Passwords, code, password string,
	commit func(context.Context, *sql.Tx, string) error) error {
	hash, ok := credentials.TokenHash(code)
	if !ok {
		return ErrInvalidResetCode
	}
	if !credentials.ValidPassword(password) {
		return ErrInvalidPassword
	}
	var account string
	err := db.QueryRowContext(ctx, `SELECT account_id FROM operator_password_resets WHERE token_hash = $1 AND expires_at > statement_timestamp()`,
		hash[:]).Scan(&account)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrInvalidResetCode
	}
	if err != nil {
		return err
	}
	record, err := passwords.Record(ctx, password)
	if err != nil {
		return err
	}
	_, err = transact(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		if _, _, _, err := LockOperatorAccount(ctx, tx, account); err != nil {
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
			return struct{}{}, ErrInvalidResetCode
		}
		if err := replacePassword(ctx, tx, account, record); err != nil {
			return struct{}{}, err
		}
		if commit != nil {
			return struct{}{}, commit(ctx, tx, account)
		}
		return struct{}{}, nil
	})
	return err
}
