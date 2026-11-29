package backend

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

const (
	GoldCurrency        = "gold"
	maxWalletBalance    = assets.MaxWalletBalance
	maxWalletCurrencies = assets.MaxWalletCurrencies
)

type WalletAmounts = assets.WalletAmounts
type WalletChange = assets.WalletChange
type ItemStack = assets.ItemStack

func validCurrencyKey(key string) bool { return assets.ValidCurrency(key) }

func goldWalletDelta(amount int64) WalletAmounts {
	if amount == 0 {
		return nil
	}
	return WalletAmounts{GoldCurrency: amount}
}

func applyWalletAndRecord(ctx context.Context, tx *sql.Tx, character, source, receipt string,
	deltas WalletAmounts) ([]WalletChange, error) {
	changes, err := assets.ApplyWallet(ctx, tx, character, GoldCurrency, source, receipt, deltas)
	return changes, assetError(err)
}

func creditReward(ctx context.Context, tx *sql.Tx, character, source, receipt string, credits WalletAmounts, item ItemStack) error {
	return assetError(assets.CreditReward(ctx, tx, character, GoldCurrency, source, receipt, credits, item))
}

func assetError(err error) error {
	switch err {
	case assets.ErrInvalid, assets.ErrInvalidAnnotation:
		return ErrInvalid
	case assets.ErrBalanceLimit, assets.ErrReceiptConflict:
		return ErrConflict
	default:
		return err
	}
}
