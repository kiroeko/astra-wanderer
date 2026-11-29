package backend

import (
	economyhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/economy"
	tradinghttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/trading"
)

func (a *API) registerEconomyRoutes() error {
	if err := economyhttp.RegisterInventory(a.Protect, a.store.Inventory); err != nil {
		return err
	}
	if err := economyhttp.RegisterRewards(a.Protect, a.store.RewardReceipts); err != nil {
		return err
	}
	return tradinghttp.RegisterPlayer(a.Protect, a.store.Market)
}
