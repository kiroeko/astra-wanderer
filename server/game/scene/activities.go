package scene

import (
	"context"
	"database/sql"
	"slices"
)

// LockActivityAccountsTx serializes activity entry decisions on the existing
// save rows. Multi-player operations lock every account in the same order.
func LockActivityAccountsTx(ctx context.Context, tx *sql.Tx, accounts ...string) error {
	if len(accounts) == 1 {
		var id string
		return tx.QueryRowContext(ctx, `SELECT account_id FROM player_saves WHERE account_id=$1 FOR NO KEY UPDATE`, accounts[0]).Scan(&id)
	}
	accounts = slices.Clone(accounts)
	slices.Sort(accounts)
	accounts = slices.Compact(accounts)
	rows, err := tx.QueryContext(ctx, `SELECT account_id FROM player_saves WHERE account_id=ANY($1::varchar[])
		ORDER BY account_id FOR NO KEY UPDATE`, accounts)
	if err != nil {
		return err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		count++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count != len(accounts) {
		return sql.ErrNoRows
	}
	return nil
}
