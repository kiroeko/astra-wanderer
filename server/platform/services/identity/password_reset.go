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

type PasswordResetMail struct {
	Recipient string
	Code      string
}

func StartPasswordReset(ctx context.Context, db *sql.DB, username string) (PasswordResetMail, error) {
	return transact(ctx, db, func(tx *sql.Tx) (PasswordResetMail, error) {
		var account, email string
		err := tx.QueryRowContext(ctx, `SELECT id, email FROM accounts
			WHERE username = $1 AND username <> '' AND email <> '' AND deletion_requested_at IS NULL
			FOR UPDATE`, username).Scan(&account, &email)
		if errors.Is(err, sql.ErrNoRows) {
			return PasswordResetMail{}, nil
		}
		if err != nil {
			return PasswordResetMail{}, err
		}
		var verified, recent bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM account_email_verifications
				WHERE account_id = $1 AND email = $2 AND verified_at IS NOT NULL),
			EXISTS (SELECT 1 FROM password_resets WHERE account_id = $1
				AND created_at > statement_timestamp() - INTERVAL '1 minute')`, account, email).Scan(&verified, &recent)
		if err != nil || !verified || recent {
			return PasswordResetMail{}, err
		}
		code, hash := credentials.NewToken()
		_, err = tx.ExecContext(ctx, `INSERT INTO password_resets (token_hash, account_id, expires_at)
			VALUES ($1, $2, statement_timestamp() + INTERVAL '20 minutes')`, hash[:], account)
		return PasswordResetMail{Recipient: email, Code: code}, err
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

// ReplacePlayerPasswordTx changes the credential of a managed username player.
// Player account administration authorizes the operator in this transaction.
func ReplacePlayerPasswordTx(ctx context.Context, tx *sql.Tx, account string, record []byte) error {
	var target string
	err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id=$1 AND role=$2 AND username<>''
		AND deletion_requested_at IS NULL FOR UPDATE`, account, Player).Scan(&target)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrForbidden
	}
	if err != nil {
		return err
	}
	return replacePassword(ctx, tx, target, record)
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
