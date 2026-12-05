package rewards

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/stamina"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

var ErrCostUnavailable = errors.New("the reward cost is unavailable")

type Cost struct {
	Currencies assets.WalletAmounts
	Item       assets.ItemStack
}

type Exchange struct {
	Source, Receipt string
	Stamina         int64
	Cost            Cost
	Currencies      assets.WalletAmounts
	Items           []assets.ItemStack
}

// RedeemTx uses the same transaction as eligibility, quota and the claim receipt.
func RedeemTx(ctx context.Context, tx *sql.Tx, writer assets.Writer, rules stamina.Rules, account string, exchange Exchange) (assets.Delivery, error) {
	if err := rules.SpendTx(ctx, tx, account, exchange.Stamina); err != nil {
		return assets.Delivery{}, err
	}
	if cost := exchange.Cost; len(cost.Currencies) != 0 || cost.Item.Quantity != 0 {
		spent, err := writer.Spend(ctx, assets.GoldCurrency, exchange.Source+"-exchange", exchange.Receipt, cost.Currencies, cost.Item)
		if err != nil {
			return assets.Delivery{}, err
		}
		if !spent {
			return assets.Delivery{}, ErrCostUnavailable
		}
	}
	return writer.DeliverReward(ctx, assets.GoldCurrency, exchange.Source+"-reward", exchange.Receipt, exchange.Currencies, exchange.Items)
}

// ClaimWindowTx samples actual opening time after the claim roster has been saved.
func ClaimWindowTx(ctx context.Context, tx *sql.Tx, lifetime time.Duration, floor, cutoff time.Time) (opened, expires time.Time, err error) {
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&opened); err != nil {
		return time.Time{}, time.Time{}, err
	}
	expires = opened.Add(lifetime)
	if !cutoff.IsZero() && cutoff.Before(expires) {
		expires = cutoff
	}
	if expires.Before(floor) {
		expires = floor
	}
	return opened, expires, nil
}
