package assets

import (
	"context"
	"database/sql"
)

// AddItem credits the locked character's inventory in the caller's transaction.
func AddItem(ctx context.Context, tx *sql.Tx, id string, item ItemStack) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO item_stacks (character_id, item_key, quantity) VALUES ($1, $2, $3)
		ON CONFLICT (character_id, item_key) DO UPDATE SET quantity = item_stacks.quantity + EXCLUDED.quantity`, id, item.Key, item.Quantity)
	return err
}
