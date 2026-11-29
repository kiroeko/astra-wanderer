package assets

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

// ExchangeItem transfers an item and its price and records both sides of the
// trade. The caller serializes the two characters and owns the transaction.
func ExchangeItem(ctx context.Context, tx *sql.Tx, seller, buyer, currency, receipt string, item ItemStack, price int64) (bool, error) {
	if seller == buyer || !keys.Valid(item.Key, 64) || item.Quantity <= 0 || price < 0 || price > MaxWalletBalance {
		return false, ErrInvalid
	}
	debited, err := debitItem(ctx, tx, seller, item)
	if err != nil || !debited {
		return false, err
	}
	if err := addItem(ctx, tx, buyer, item); err != nil {
		return false, err
	}
	var income, payment WalletAmounts
	if price != 0 {
		income = WalletAmounts{currency: price}
		payment = WalletAmounts{currency: -price}
	}
	sold := ItemStack{Key: item.Key, Quantity: -item.Quantity}
	if _, err := applyLedgerChange(ctx, tx, seller, currency, "trade", receipt, income, sold); err != nil {
		return false, err
	}
	_, err = applyLedgerChange(ctx, tx, buyer, currency, "trade", receipt, payment, item)
	return err == nil, err
}
