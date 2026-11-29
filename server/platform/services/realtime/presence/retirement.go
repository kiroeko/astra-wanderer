package presence

import (
	"context"
	"database/sql"
)

func RetireAccountTx(ctx context.Context, tx *sql.Tx, account string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM account_presence WHERE account_id = $1`, account)
	return err
}
