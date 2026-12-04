package subscriptions

import (
	"context"
	"database/sql"
)

// RetireAccountTx keeps payment history and its agreement reference, while
// clearing provider and local identity bindings. Unpaid agreements are purged.
func RetireAccountTx(ctx context.Context, tx *sql.Tx, account string) error {
	if _, err := tx.ExecContext(ctx, `SELECT subscription_id FROM platform_subscriptions
		WHERE account_id = $1 ORDER BY provider_key, subscription_id FOR UPDATE`, account); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM platform_subscriptions s WHERE s.account_id = $1
		AND NOT EXISTS (SELECT 1 FROM platform_subscription_payments p
			WHERE p.provider_key = s.provider_key AND p.subscription_id = s.subscription_id)`, account); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE platform_subscriptions SET account_id = '', external_owner_hash = ''::bytea
		WHERE account_id = $1`, account)
	return err
}
