package tournaments

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

type PayoutState struct {
	Winner string
	Closed bool
	Paid   bool
	Gold   int64
	Item   assets.ItemStack
}

func PayoutCompletedTx(ctx context.Context, tx *sql.Tx, id string) (bool, error) {
	var paid bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tournaments WHERE id = $1 AND payout_completed_at IS NOT NULL)`, id).Scan(&paid)
	return paid, err
}

// DeliverPayoutTx locks the final standing, runs the delivery use case and
// marks the obligation complete in the same transaction. The callback checks
// the stored terms even on a retry and applies effects only when Paid is false.
func DeliverPayoutTx(ctx context.Context, tx *sql.Tx, id string, deliver func(PayoutState) error) error {
	var payout PayoutState
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(winner_id, ''), settled_at IS NOT NULL, payout_completed_at IS NOT NULL,
		reward_gold, reward_item, reward_qty FROM tournaments WHERE id = $1 FOR UPDATE`, id).
		Scan(&payout.Winner, &payout.Closed, &payout.Paid, &payout.Gold, &payout.Item.Key, &payout.Item.Quantity)
	if err != nil {
		return err
	}
	if err := deliver(payout); err != nil || payout.Paid {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE tournaments SET payout_completed_at = statement_timestamp() WHERE id = $1`, id)
	return err
}
