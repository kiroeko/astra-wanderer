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
