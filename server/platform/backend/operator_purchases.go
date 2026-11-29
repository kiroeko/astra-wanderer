package backend

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/platform/application/commerce"
	commercehttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/commerce"
)

type operatorPurchase = commerce.OperatorPurchase
type operatorPurchasePage = commerce.OperatorPurchasePage

func (a *API) registerOperatorPurchaseRoutes() error {
	providers := make([]commerce.SettlementProvider, 0, len(a.platforms))
	for key, config := range a.platforms {
		if config.OrderVerifier != nil {
			providers = append(providers, settlementProvider(key, config))
		}
	}
	return commercehttp.RegisterOperatorPurchases(a.operator, a.store.purchases, providers, func(ctx context.Context, actor Identity) error {
		return a.authorizeOperator(ctx, actor, "purchases.read")
	})
}
