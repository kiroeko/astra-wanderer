package backend

import (
	"context"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/subscriptions"
)

// RefreshDuePlatformSubscriptionAgreements reconciles the next agreement with its provider.
func (a *API) RefreshDuePlatformSubscriptionAgreements(ctx context.Context, provider string) error {
	config := a.platforms[provider]
	if config.AgreementProvider == nil {
		return nil
	}
	return subscriptions.RefreshDueAgreement(ctx, a.store.db, provider,
		func(ctx context.Context, external, subscription, product string) error {
			proof, err := verifyPlatformAgreement(ctx, config.AgreementProvider, external, subscription, product)
			if err == nil {
				_, err = a.store.ApplyPlatformSubscriptionAgreement(ctx, provider, config.Subscriptions[product], proof)
			}
			if errors.Is(err, ErrNotFound) {
				return subscriptions.ErrNotFound
			}
			return err
		})
}
