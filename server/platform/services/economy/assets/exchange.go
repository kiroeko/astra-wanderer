package assets

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

// ExchangeWith transfers an item and its price and records both sides of the
// trade. The trade use case owns the offer and its retry receipt.
func (seller Writer) ExchangeWith(ctx context.Context, buyer Writer, currency, receipt string, item ItemStack, price int64) (bool, error) {
	if seller.tx == nil || seller.tx != buyer.tx || seller.character == buyer.character || !validReceipt("trade", receipt) ||
		!keys.Valid(item.Key, 64) || item.Quantity <= 0 || item.Quantity > MaxWalletBalance || price < 0 || price > MaxWalletBalance {
		return false, ErrInvalid
	}
	var income, payment WalletAmounts
	if price != 0 {
		income = WalletAmounts{currency: price}
		payment = WalletAmounts{currency: -price}
	}
	sellerPlan, err := seller.planWallet(ctx, currency, income)
	if err != nil {
		return false, err
	}
	buyerPlan, err := buyer.planWallet(ctx, currency, payment)
	if err != nil {
		return false, err
	}
	debited, err := debitItem(ctx, seller.tx, seller.character, item)
	if err != nil || !debited {
		return false, err
	}
	if err := addItem(ctx, buyer.tx, buyer.character, item); err != nil {
		return false, err
	}
	sold := ItemStack{Key: item.Key, Quantity: -item.Quantity}
	if err := seller.commitChange(ctx, sellerPlan, "trade", receipt, income, sold); err != nil {
		return false, err
	}
	err = buyer.commitChange(ctx, buyerPlan, "trade", receipt, payment, item)
	return err == nil, err
}
