package backend

import (
	"github.com/kiroeko/astra-wanderer/server/platform/application/commerce"
	commercehttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/commerce"
)

func purchaseProvider(config PlatformConfig) commerce.PurchaseProvider {
	return commerce.PurchaseProvider{Key: config.Key, Verify: config.PurchaseVerifier, Products: config.Products, Subscriptions: config.Subscriptions}
}

func (a *API) registerPurchaseRoutes() error {
	providers := make([]commerce.PurchaseProvider, 0, len(a.platforms))
	for _, config := range a.platforms {
		if config.PurchaseVerifier != nil {
			providers = append(providers, purchaseProvider(config))
		}
	}
	return commercehttp.RegisterPurchases(a.Protect, a.store.purchases, providers,
		bindGameOperation[PlatformPurchaseHookInput, PlatformPurchaseHookView](a, "purchases.redeem"))
}
