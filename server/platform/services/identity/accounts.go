package identity

import (
	"context"
	"database/sql"
)

// LockAccounts locks active accounts in the supplied canonical ID order.
// A no-key lock keeps foreign-key writes, such as inbox delivery, compatible.
func LockAccounts(ctx context.Context, tx *sql.Tx, orderedIDs ...string) error {
	for _, id := range orderedIDs {
		var found string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 AND deletion_requested_at IS NULL
			FOR NO KEY UPDATE`, id).Scan(&found); err != nil {
			return err
		}
	}
	return nil
}

// InsertAccount writes an account with its previously derived password record.
func InsertAccount(ctx context.Context, writer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, account Account, password []byte, template string, mfaRequired bool) error {
	_, err := writer.ExecContext(ctx, `INSERT INTO accounts
		(id, email, username, display_name, password_hash, role, operator_acl_key, operator_mfa_required)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), $8)`,
		account.ID, account.Email, account.Username, account.DisplayName, password, account.Role, template, mfaRequired)
	return err
}
