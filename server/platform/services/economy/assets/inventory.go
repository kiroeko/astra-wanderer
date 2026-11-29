package assets

import (
	"context"
	"database/sql"
	"errors"
)

// ReadItems returns the character's nonempty item stacks in key order.
func ReadItems(ctx context.Context, query assetReader, character string) ([]ItemStack, error) {
	rows, err := query.QueryContext(ctx, `SELECT item_key, quantity FROM item_stacks
		WHERE character_id = $1 AND quantity > 0 ORDER BY item_key`, character)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]ItemStack, 0)
	for rows.Next() {
		var stack ItemStack
		if err := rows.Scan(&stack.Key, &stack.Quantity); err != nil {
			return nil, err
		}
		items = append(items, stack)
	}
	return items, rows.Err()
}

// ReadItemQuantity treats a missing stack as zero.
func ReadItemQuantity(ctx context.Context, tx *sql.Tx, character, key string) (int64, error) {
	var quantity int64
	err := tx.QueryRowContext(ctx, `SELECT quantity FROM item_stacks WHERE character_id = $1 AND item_key = $2`, character, key).Scan(&quantity)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return quantity, err
}

// AddItem credits the locked character's inventory in the caller's transaction.
func AddItem(ctx context.Context, tx *sql.Tx, id string, item ItemStack) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO item_stacks (character_id, item_key, quantity) VALUES ($1, $2, $3)
		ON CONFLICT (character_id, item_key) DO UPDATE SET quantity = item_stacks.quantity + EXCLUDED.quantity`, id, item.Key, item.Quantity)
	return err
}

// DebitItem takes items from a locked character's inventory. A missing or
// insufficient stack is unchanged. The caller records any combined ledger entry.
func DebitItem(ctx context.Context, tx *sql.Tx, character string, item ItemStack) (bool, error) {
	if item.Quantity <= 0 {
		return false, ErrInvalid
	}
	result, err := tx.ExecContext(ctx, `UPDATE item_stacks SET quantity = quantity - $3
		WHERE character_id = $1 AND item_key = $2 AND quantity >= $3`, character, item.Key, item.Quantity)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

// SpendItem debits the item and writes its ledger entry in the caller's transaction.
func SpendItem(ctx context.Context, tx *sql.Tx, character, source, receipt string, item ItemStack) (bool, error) {
	debited, err := DebitItem(ctx, tx, character, item)
	if err != nil || !debited {
		return debited, err
	}
	item.Quantity = -item.Quantity
	err = RecordItemChange(ctx, tx, character, source, receipt, item)
	return err == nil, err
}
