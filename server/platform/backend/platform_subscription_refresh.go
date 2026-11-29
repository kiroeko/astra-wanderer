package backend

import "context"

// RefreshDuePlatformSubscriptionAgreements reconciles the next agreement with its provider.
func (a *API) RefreshDuePlatformSubscriptionAgreements(ctx context.Context, provider string) error {
	return a.store.subscriptions.Refresh(ctx, subscriptionProvider(provider, a.platforms[provider]))
}
