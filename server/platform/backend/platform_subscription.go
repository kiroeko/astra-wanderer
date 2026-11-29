package backend

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/platform/application/commerce"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/subscriptions"
)

type PlatformSubscriptionPlan = subscriptions.Plan
type PlatformSubscription = subscriptions.View
type PlatformSubscriptionStatus = subscriptions.AgreementStatus

const (
	PlatformSubscriptionActive     = subscriptions.AgreementActive
	PlatformSubscriptionCanceled   = subscriptions.AgreementCanceled
	PlatformSubscriptionProcessing = subscriptions.AgreementProcessing
)

var (
	ErrSubscriptionOwnerUnavailable = subscriptions.ErrOwnerUnavailable
	ErrSubscriptionPlanUnavailable  = subscriptions.ErrPlanUnavailable
)

type PlatformAgreementProvider = commerce.AgreementProvider
type VerifiedSubscriptionAgreement = commerce.AgreementEvidence

type VerifiedSubscriptionPayment = commerce.SubscriptionPayment

func ValidatePlatformSubscriptionPlans(plans map[string]PlatformSubscriptionPlan) error {
	for sku, plan := range plans {
		if !ValidKey(sku, 64) || !plan.Valid() {
			return ErrInvalid
		}
	}
	return nil
}

// ApplyPlatformSubscriptionAgreement consumes normalized evidence from a trusted
// provider adapter. It does not create or extend a paid interval.
func (s *Store) ApplyPlatformSubscriptionAgreement(ctx context.Context, provider string, plan PlatformSubscriptionPlan,
	proof VerifiedSubscriptionAgreement) (PlatformSubscription, error) {
	view, err := subscriptions.ApplyAgreement(ctx, s.db, provider, plan, proof)
	return view, commerce.SubscriptionError(err)
}

// ApplyPlatformSubscriptionPayment records a charge's latest settlement state.
// The original transaction remains attached to its agreement and paid interval.
func (s *Store) ApplyPlatformSubscriptionPayment(ctx context.Context, provider string, plan PlatformSubscriptionPlan,
	proof VerifiedSubscriptionPayment) (PlatformSubscription, error) {
	view, err := s.subscriptions.ApplyPayment(ctx, provider, plan, proof)
	return view, commerce.SubscriptionError(err)
}

// PlatformSubscriptionPlan returns the terms retained with an established agreement.
func (s *Store) PlatformSubscriptionPlan(ctx context.Context, provider, subscriptionID string) (string, PlatformSubscriptionPlan, error) {
	product, plan, err := subscriptions.RetainedPlan(ctx, s.db, provider, subscriptionID)
	return product, plan, commerce.SubscriptionError(err)
}

// HasPlatformEntitlement authorizes the account against its settled payment intervals.
func (s *Store) HasPlatformEntitlement(ctx context.Context, account, entitlement string) (bool, error) {
	allowed, err := subscriptions.AccountHasAccess(ctx, s.db, account, entitlement)
	return allowed, commerce.SubscriptionError(err)
}
