package backend

import (
	"context"
	"errors"
	"time"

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

// PlatformAgreementProvider works with an account's linked provider identity
// and independently reports renewal status. Only payment evidence grants time.
type PlatformAgreementProvider interface {
	VerifySubscriptionAgreement(ctx context.Context, externalAccountID, subscriptionID string) (VerifiedSubscriptionAgreement, error)
	CancelSubscriptionAgreement(ctx context.Context, externalAccountID, subscriptionID string) error
}

type VerifiedSubscriptionAgreement = subscriptions.AgreementEvidence

type VerifiedSubscriptionPayment struct {
	SubscriptionID, TransactionID, Product, Currency, AccountID, ExternalAccountID string
	Amount                                                                         int64
	PeriodStart, PeriodEnd, UpdatedAt                                              time.Time
	State                                                                          PlatformOrderState
	// Reinstated requires separate trusted evidence that a settled reversal
	// was rescinded. A later ordinary Paid report is insufficient.
	Reinstated bool
}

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
	return view, subscriptionError(err)
}

// ApplyPlatformSubscriptionPayment records a charge's latest settlement state.
// The original transaction remains attached to its agreement and paid interval.
func (s *Store) ApplyPlatformSubscriptionPayment(ctx context.Context, provider string, plan PlatformSubscriptionPlan,
	proof VerifiedSubscriptionPayment) (PlatformSubscription, error) {
	view, err := subscriptions.ApplyPayment(ctx, s.db, provider, plan, proof.evidence())
	return view, subscriptionError(err)
}

func (proof VerifiedSubscriptionPayment) evidence() subscriptions.PaymentEvidence {
	return subscriptions.PaymentEvidence{
		SubscriptionID:    proof.SubscriptionID,
		TransactionID:     proof.TransactionID,
		Product:           proof.Product,
		Currency:          proof.Currency,
		AccountID:         proof.AccountID,
		ExternalAccountID: proof.ExternalAccountID,
		Amount:            proof.Amount,
		PeriodStart:       proof.PeriodStart,
		PeriodEnd:         proof.PeriodEnd,
		UpdatedAt:         proof.UpdatedAt,
		State:             subscriptions.PaymentState(proof.State),
		Reinstated:        proof.Reinstated,
	}
}

// PlatformSubscriptionPlan returns the terms retained with an established agreement.
func (s *Store) PlatformSubscriptionPlan(ctx context.Context, provider, subscriptionID string) (string, PlatformSubscriptionPlan, error) {
	product, plan, err := subscriptions.RetainedPlan(ctx, s.db, provider, subscriptionID)
	return product, plan, subscriptionError(err)
}

// HasPlatformEntitlement authorizes the account against its settled payment intervals.
func (s *Store) HasPlatformEntitlement(ctx context.Context, account, entitlement string) (bool, error) {
	allowed, err := subscriptions.AccountHasAccess(ctx, s.db, account, entitlement)
	return allowed, subscriptionError(err)
}

func subscriptionError(err error) error {
	switch {
	case errors.Is(err, subscriptions.ErrInvalid):
		return ErrInvalid
	case errors.Is(err, subscriptions.ErrConflict):
		return ErrConflict
	case errors.Is(err, subscriptions.ErrForbidden):
		return ErrForbidden
	case errors.Is(err, subscriptions.ErrNotFound):
		return ErrNotFound
	default:
		return err
	}
}
