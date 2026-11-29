package backend

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/platform/application/commerce"
	commercehttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/commerce"
)

type platformSubscriptionPage = commerce.SubscriptionPage
type operatorSubscriptionDetail = commerce.SubscriptionDetail

func subscriptionProvider(provider string, config PlatformConfig) commerce.SubscriptionProvider {
	return commerce.SubscriptionProvider{Key: provider, AgreementProvider: config.AgreementProvider, Subscriptions: config.Subscriptions}
}

func (a *API) registerSubscriptionRoutes() error {
	providers := make([]commerce.SubscriptionProvider, 0, len(a.platforms))
	for key, config := range a.platforms {
		if config.AgreementProvider != nil {
			providers = append(providers, subscriptionProvider(key, config))
		}
	}
	if err := commercehttp.RegisterPlayerSubscriptions(a.Protect, a.store.subscriptions, providers); err != nil {
		return err
	}
	return commercehttp.RegisterOperatorSubscriptions(a.operator, a.store.subscriptions, providers, func(ctx context.Context, actor Identity) error {
		return a.authorizeOperator(ctx, actor, "purchases.read")
	})
}
