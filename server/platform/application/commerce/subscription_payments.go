package commerce

import (
	"context"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/subscriptions"
)

type SubscriptionPayment struct {
	SubscriptionID, TransactionID, Product, Currency, AccountID, ExternalAccountID string
	Amount                                                                         int64
	PeriodStart, PeriodEnd, UpdatedAt                                              time.Time
	State                                                                          OrderState
	// Reinstated requires separate trusted evidence that a settled reversal
	// was rescinded. A later ordinary Paid report is insufficient.
	Reinstated bool
}

func (proof SubscriptionPayment) evidence() subscriptions.PaymentEvidence {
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

func (s *Subscriptions) ApplyPayment(ctx context.Context, provider string, plan subscriptions.Plan, proof SubscriptionPayment) (subscriptions.View, error) {
	view, err := subscriptions.ApplyPayment(ctx, s.db, provider, plan, proof.evidence())
	return view, SubscriptionError(err)
}
