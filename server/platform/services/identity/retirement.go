package identity

import (
	"context"
	"database/sql"
)

func RetireProviderIdentitiesTx(ctx context.Context, tx *sql.Tx, account string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM platform_identities WHERE account_id = $1`, account)
	return err
}

func RetirePasswordResetsTx(ctx context.Context, tx *sql.Tx, account string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM password_resets WHERE account_id = $1`, account)
	return err
}
