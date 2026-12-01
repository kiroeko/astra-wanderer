package assets

import (
	"context"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

// CreditReward grants currencies and an optional item together with one
// ledger entry. The same source, receipt and award replay without crediting.
func (w Writer) CreditReward(ctx context.Context, primaryCurrency, source, receipt string, credits WalletAmounts, item ItemStack) error {
	if w.tx == nil || !validReceipt(source, receipt) || !ValidBundle(credits, item) {
		return ErrInvalid
	}
	if previous, err := w.replayed(ctx, source, receipt, credits, item); err != nil || previous {
		return err
	}
	plan, err := w.planWallet(ctx, primaryCurrency, credits)
	if err != nil {
		return err
	}
	if item.Quantity != 0 {
		if err := addItem(ctx, w.tx, w.character, item); err != nil {
			return err
		}
	}
	return w.commitChange(ctx, plan, source, receipt, credits, item)
}

// Spend debits a bundle when all costs are available and records the debit.
// Insufficient holdings leave no receipt. A completed debit replays as true.
func (w Writer) Spend(ctx context.Context, primaryCurrency, source, receipt string, costs WalletAmounts, item ItemStack) (bool, error) {
	return w.spend(ctx, primaryCurrency, source, receipt, costs, item, false)
}

// ReverseReward removes a delivered bundle and clears a stack it depleted.
func (w Writer) ReverseReward(ctx context.Context, primaryCurrency, source, receipt string, costs WalletAmounts, item ItemStack) (bool, error) {
	return w.spend(ctx, primaryCurrency, source, receipt, costs, item, true)
}

func (w Writer) spend(ctx context.Context, primaryCurrency, source, receipt string, costs WalletAmounts, item ItemStack, clearEmptyStack bool) (bool, error) {
	if w.tx == nil || !validReceipt(source, receipt) || !ValidBundle(costs, item) {
		return false, ErrInvalid
	}
	deltas := make(WalletAmounts, len(costs))
	for currency, amount := range costs {
		deltas[currency] = -amount
	}
	signedItem := ItemStack{Key: item.Key, Quantity: -item.Quantity}
	if previous, err := w.replayed(ctx, source, receipt, deltas, signedItem); err != nil || previous {
		return previous, err
	}
	plan, err := w.planWallet(ctx, primaryCurrency, deltas)
	if errors.Is(err, ErrBalanceLimit) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if item.Quantity != 0 {
		debited, err := debitItem(ctx, w.tx, w.character, item)
		if err != nil || !debited {
			return false, err
		}
		if clearEmptyStack {
			if _, err := w.tx.ExecContext(ctx, `DELETE FROM item_stacks WHERE character_id = $1 AND item_key = $2 AND quantity = 0`, w.character, item.Key); err != nil {
				return false, err
			}
		}
	}
	err = w.commitChange(ctx, plan, source, receipt, deltas, signedItem)
	return err == nil, err
}

// ValidBundle checks a positive currency and item bundle before authoring or applying a grant.
func ValidBundle(amounts WalletAmounts, item ItemStack) bool {
	if len(amounts) > MaxWalletCurrencies || item.Quantity < 0 || item.Quantity > MaxWalletBalance ||
		item.Quantity == 0 && (item.Key != "" || len(amounts) == 0) || item.Quantity > 0 && !keys.Valid(item.Key, 64) {
		return false
	}
	for currency, amount := range amounts {
		if !ValidCurrency(currency) || amount <= 0 || amount > MaxWalletBalance {
			return false
		}
	}
	return true
}
