package identity

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
)

var (
	ErrInvalidResetCode = errors.New("password recovery code is invalid or expired")
	ErrInvalidPassword  = errors.New("invalid request")
)

func StartPasswordReset(ctx context.Context, db *sql.DB, email string) (string, error) {
	return transact(ctx, db, func(tx *sql.Tx) (string, error) {
		var account string
		err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE email = $1 AND email <> '' FOR UPDATE`, email).Scan(&account)
		if errors.Is(err, sql.ErrNoRows) {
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
		code, hash := credentials.NewToken()
		_, err = tx.ExecContext(ctx, `INSERT INTO password_resets (token_hash, account_id, expires_at)
			VALUES ($1, $2, statement_timestamp() + INTERVAL '20 minutes')`, hash[:], account)
		return code, err
	})
}

func ResetPassword(ctx context.Context, db *sql.DB, passwords *credentials.Passwords, code, password string) error {
	if !credentials.ValidPassword(password) {
		return ErrInvalidPassword
	}
	hash, ok := credentials.TokenHash(strings.TrimSpace(code))
	if !ok {
		return ErrInvalidResetCode
	}
	var account string
	err := db.QueryRowContext(ctx, `SELECT account_id FROM password_resets
		WHERE token_hash = $1 AND expires_at > statement_timestamp()`, hash[:]).Scan(&account)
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
		if err := LockAccounts(ctx, tx, account); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return struct{}{}, ErrInvalidResetCode
			}
			return struct{}{}, err
		}
		var owner string
		err := tx.QueryRowContext(ctx, `SELECT account_id FROM password_resets
			WHERE token_hash = $1 AND account_id = $2 AND expires_at > statement_timestamp() FOR UPDATE`, hash[:], account).Scan(&owner)
		if errors.Is(err, sql.ErrNoRows) {
			return struct{}{}, ErrInvalidResetCode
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

func PruneExpiredPasswordResets(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, `DELETE FROM password_resets WHERE token_hash IN (
		SELECT token_hash FROM password_resets WHERE expires_at <= statement_timestamp()
		ORDER BY expires_at, token_hash LIMIT 1000 FOR UPDATE SKIP LOCKED)`)
	return err
}
