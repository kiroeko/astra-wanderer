package identity

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
)

// EnsurePasswordAdminTx provisions the administrator selected by a service
// installer. Retrying with the original credentials keeps the existing record.
// An occupied username or changed credential requires explicit operator action.
func EnsurePasswordAdminTx(ctx context.Context, tx *sql.Tx, passwords *credentials.Passwords, username, name, password string) error {
	username, valid := NormalizeUsername(username)
	if !valid || !credentials.ValidPassword(password) {
		return ErrInvalidAccount
	}
	var role Role
	var hash []byte
	err := tx.QueryRowContext(ctx, `SELECT role, password_hash FROM accounts WHERE username = $1 AND deletion_requested_at IS NULL FOR UPDATE`, username).
		Scan(&role, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		_, err := CreatePasswordAccount(ctx, tx, passwords, PasswordRegistration{
			Username: username, DisplayName: name, Password: password,
		}, Admin)
		return err
	}
	if err != nil {
		return err
	}
	matches, err := passwords.Matches(ctx, password, hash)
	if err != nil {
		return err
	}
	if !matches || role != Admin {
		return errors.New("an existing account does not match the configured administrator")
	}
	return nil
}

// LoginPasswordOnlyOperator uses the operator password budget and accepts
// only accounts that neither require nor have enabled a second factor.
// This entry requires the staff session schema.
func LoginPasswordOnlyOperator(ctx context.Context, db *sql.DB, passwords *credentials.Passwords, identifier, password string) (Session, error) {
	return WithOperatorPassword(ctx, db, passwords, identifier, password,
		func(tx *sql.Tx, account Account, _ []byte, _ time.Time) (Session, error) {
			var requiresFactor bool
			err := tx.QueryRowContext(ctx, `SELECT a.operator_mfa_required OR COALESCE(f.enabled, false)
				FROM accounts a LEFT JOIN operator_factors f ON f.account_id = a.id
				WHERE a.id = $1 AND a.deletion_requested_at IS NULL`, account.ID).Scan(&requiresFactor)
			if errors.Is(err, sql.ErrNoRows) || requiresFactor {
				return Session{}, ErrForbidden
			}
			if err != nil {
				return Session{}, err
			}
			return IssueSession(ctx, tx, Identity{Account: account, SessionID: rand.Text(), Scope: "operator"}, "")
		})
}
