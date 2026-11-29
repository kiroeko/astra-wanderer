package assets

import (
	"context"
	"database/sql"
	"errors"
)

// ReverseDelivery removes a complete grant from a locked character and appends
// its inverse ledger entry. Insufficient assets leave every balance unchanged.
func ReverseDelivery(ctx context.Context, tx *sql.Tx, character, currency, source, receipt string,
	amount int64, item ItemStack) (bool, error) {
	if amount < 0 || item.Quantity < 0 || amount == 0 && item.Quantity == 0 {
		return false, ErrInvalid
	}
	if amount > 0 {
		balances, err := ReadWallet(ctx, tx, character)
		if err != nil || balances[currency] < amount {
			return false, err
		}
	}
	if item.Quantity > 0 {
		var quantity int64
		err := tx.QueryRowContext(ctx, `SELECT quantity FROM item_stacks WHERE character_id = $1 AND item_key = $2`,
			character, item.Key).Scan(&quantity)
		if errors.Is(err, sql.ErrNoRows) || err == nil && quantity < item.Quantity {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if quantity == item.Quantity {
			_, err = tx.ExecContext(ctx, `DELETE FROM item_stacks WHERE character_id = $1 AND item_key = $2`, character, item.Key)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE item_stacks SET quantity = quantity - $3
				WHERE character_id = $1 AND item_key = $2`, character, item.Key, item.Quantity)
		}
		if err != nil {
			return false, err
		}
	}
	var deltas WalletAmounts
	if amount > 0 {
		deltas = WalletAmounts{currency: -amount}
	}
	item.Quantity = -item.Quantity
	_, err := Apply(ctx, tx, character, currency, source, receipt, deltas, item)
	return err == nil, err
}
