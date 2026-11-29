package results

import (
	"context"
	"database/sql"
)

// RetireRoomRewardRecipientsTx drops personal receipts while keeping the
// result digest that prevents an old room reward from being issued again.
func RetireRoomRewardRecipientsTx(ctx context.Context, tx *sql.Tx, characters []string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM room_reward_receipts WHERE character_id = ANY($1::varchar[])`, characters)
	return err
}
