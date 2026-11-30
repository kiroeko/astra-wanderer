package backend

import "github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"

const (
	GoldCurrency        = assets.GoldCurrency
	maxWalletBalance    = assets.MaxWalletBalance
	maxWalletCurrencies = assets.MaxWalletCurrencies
)

type WalletAmounts = assets.WalletAmounts
type WalletChange = assets.WalletChange
type ItemStack = assets.ItemStack

func validCurrencyKey(key string) bool { return assets.ValidCurrency(key) }
