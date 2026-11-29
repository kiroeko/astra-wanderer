package subscriptions

import (
	"context"
	"database/sql"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

// PaymentEvidence binds a provider transaction to an agreement and paid interval.
type PaymentEvidence struct {
	SubscriptionID, TransactionID, Product, Currency, AccountID, ExternalAccountID string
	Amount                                                                         int64
	PeriodStart, PeriodEnd, UpdatedAt                                              time.Time
	State                                                                          PaymentState
	// Reinstated requires independent evidence that a settled reversal was rescinded.
	Reinstated bool
}

// ApplyPayment records a charge's latest settlement state.
// The original transaction remains attached to its agreement and paid interval.
func ApplyPayment(ctx context.Context, db *sql.DB, provider string, plan Plan,
	proof PaymentEvidence) (View, error) {
	state := proof.State
	start, end, at := proof.PeriodStart.UTC().Truncate(time.Microsecond), proof.PeriodEnd.UTC().Truncate(time.Microsecond),
		proof.UpdatedAt.UTC().Truncate(time.Microsecond)
	if !keys.Valid(proof.TransactionID, 64) || !validCurrency(proof.Currency) || proof.Amount <= 0 ||
		!validEvidenceTime(at) || start.IsZero() || !end.After(start) ||
		end.After(start.AddDate(5, 0, 0)) || state.Rank() == 0 ||
		proof.Reinstated && state != PaymentPaid {
		return View{}, ErrInvalid
	}
	binding := subscriptionIdentity{provider, proof.SubscriptionID, proof.Product, proof.AccountID, proof.ExternalAccountID}
	return transact(ctx, db, func(tx *sql.Tx) (View, error) {
		row, err := lockSubscription(ctx, tx, binding, plan, "")
		if err != nil {
			return View{}, err
		}
		if proof.Currency != row.currency || proof.Amount != row.amount {
			return View{}, ErrConflict
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO platform_subscription_payments
			(provider_key, subscription_id, transaction_id, state, period_start, period_end, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (provider_key, transaction_id) DO NOTHING`,
			provider, proof.SubscriptionID, proof.TransactionID, state, start, end, at)
		if err != nil {
			return View{}, err
		}
		inserted, err := result.RowsAffected()
		if err != nil {
			return View{}, err
		}
		changed := inserted != 0
		if !changed {
			changed, err = advancePayment(ctx, tx, provider, proof, state, start, end, at)
			if err != nil {
				return View{}, err
			}
		}
		if changed {
			if _, err := tx.ExecContext(ctx, `UPDATE platform_subscriptions SET updated_at = statement_timestamp()
				WHERE provider_key = $1 AND subscription_id = $2`, provider, proof.SubscriptionID); err != nil {
				return View{}, err
			}
		}
		return Read(ctx, tx, provider, proof.SubscriptionID)
	})
}

func advancePayment(ctx context.Context, tx *sql.Tx, provider string, proof PaymentEvidence,
	state PaymentState, start, end, at time.Time) (bool, error) {
	var subscriptionID string
	var previous Payment
	if err := tx.QueryRowContext(ctx, `SELECT subscription_id, period_start, period_end, state, updated_at
		FROM platform_subscription_payments WHERE provider_key = $1 AND transaction_id = $2 FOR UPDATE`,
		provider, proof.TransactionID).Scan(&subscriptionID, &previous.PeriodStart, &previous.PeriodEnd, &previous.State, &previous.UpdatedAt); err != nil {
		return false, err
	}
	if subscriptionID != proof.SubscriptionID || !start.Equal(previous.PeriodStart) || !end.Equal(previous.PeriodEnd) {
		return false, ErrConflict
	}
	if at.Before(previous.UpdatedAt) || at.Equal(previous.UpdatedAt) && state.Rank() <= previous.State.Rank() {
		return false, nil
	}
	if previous.State != PaymentPaid && state == PaymentPaid && !proof.Reinstated {
		return false, ErrConflict
	}
	_, err := tx.ExecContext(ctx, `UPDATE platform_subscription_payments SET state = $3, updated_at = $4
		WHERE provider_key = $1 AND transaction_id = $2`, provider, proof.TransactionID, state, at)
	return err == nil, err
}
