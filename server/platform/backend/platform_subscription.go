package backend

import (
	"bytes"
	"context"
	"database/sql"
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
	ErrSubscriptionOwnerUnavailable = errors.New("no linked subscription owner")
	ErrSubscriptionPlanUnavailable  = errors.New("no configured subscription plan")
)

// PlatformAgreementProvider works with an account's linked provider identity
// and independently reports renewal status. Only payment evidence grants time.
type PlatformAgreementProvider interface {
	VerifySubscriptionAgreement(ctx context.Context, externalAccountID, subscriptionID string) (VerifiedSubscriptionAgreement, error)
	CancelSubscriptionAgreement(ctx context.Context, externalAccountID, subscriptionID string) error
}

type VerifiedSubscriptionAgreement struct {
	SubscriptionID, Product, AccountID, ExternalAccountID string
	Status                                                PlatformSubscriptionStatus
	UpdatedAt                                             time.Time
}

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
	return InTx(ctx, s, func(tx *sql.Tx) (PlatformSubscription, error) {
		return applyPlatformAgreement(ctx, tx, provider, plan, proof, "")
	})
}

func applyPlatformAgreement(ctx context.Context, tx *sql.Tx, provider string, plan PlatformSubscriptionPlan,
	proof VerifiedSubscriptionAgreement, expectedAccount string) (PlatformSubscription, error) {
	if proof.Status.Rank() == 0 || !subscriptionTimeValid(proof.UpdatedAt) {
		return PlatformSubscription{}, ErrInvalid
	}
	identity := subscriptionIdentity{provider, proof.SubscriptionID, proof.Product, proof.AccountID, proof.ExternalAccountID}
	row, err := lockPlatformSubscription(ctx, tx, identity, plan, expectedAccount)
	if err != nil {
		return PlatformSubscription{}, err
	}
	at := proof.UpdatedAt.UTC().Truncate(time.Microsecond)
	if row.billingUpdatedAt == nil || at.After(*row.billingUpdatedAt) ||
		at.Equal(*row.billingUpdatedAt) && proof.Status.Rank() > row.billingStatus.Rank() {
		if _, err := tx.ExecContext(ctx, `UPDATE platform_subscriptions SET billing_status = $3, billing_updated_at = $4,
			updated_at = statement_timestamp() WHERE provider_key = $1 AND subscription_id = $2`,
			provider, proof.SubscriptionID, proof.Status, at); err != nil {
			return PlatformSubscription{}, err
		}
	}
	return subscriptions.Read(ctx, tx, provider, proof.SubscriptionID)
}

// ApplyPlatformSubscriptionPayment records a charge's latest settlement state.
// The original transaction remains attached to its agreement and paid interval.
func (s *Store) ApplyPlatformSubscriptionPayment(ctx context.Context, provider string, plan PlatformSubscriptionPlan,
	proof VerifiedSubscriptionPayment) (PlatformSubscription, error) {
	state := subscriptions.PaymentState(proof.State)
	start, end, at := proof.PeriodStart.UTC().Truncate(time.Microsecond), proof.PeriodEnd.UTC().Truncate(time.Microsecond),
		proof.UpdatedAt.UTC().Truncate(time.Microsecond)
	if !ValidKey(proof.TransactionID, 64) || !validCurrency(proof.Currency) || proof.Amount <= 0 ||
		!subscriptionTimeValid(at) || start.IsZero() || !end.After(start) ||
		end.After(start.AddDate(5, 0, 0)) || state.Rank() == 0 ||
		proof.Reinstated && state != subscriptions.PaymentPaid {
		return PlatformSubscription{}, ErrInvalid
	}
	identity := subscriptionIdentity{provider, proof.SubscriptionID, proof.Product, proof.AccountID, proof.ExternalAccountID}
	return InTx(ctx, s, func(tx *sql.Tx) (PlatformSubscription, error) {
		row, err := lockPlatformSubscription(ctx, tx, identity, plan, "")
		if err != nil {
			return PlatformSubscription{}, err
		}
		if proof.Currency != row.currency || proof.Amount != row.amount {
			return PlatformSubscription{}, ErrConflict
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO platform_subscription_payments
			(provider_key, subscription_id, transaction_id, state, period_start, period_end, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (provider_key, transaction_id) DO NOTHING`,
			provider, proof.SubscriptionID, proof.TransactionID, state, start, end, at)
		if err != nil {
			return PlatformSubscription{}, err
		}
		inserted, err := result.RowsAffected()
		if err != nil {
			return PlatformSubscription{}, err
		}
		changed := inserted != 0
		if !changed {
			changed, err = advancePlatformSubscriptionPayment(ctx, tx, provider, proof, state, start, end, at)
			if err != nil {
				return PlatformSubscription{}, err
			}
		}
		if changed {
			if _, err := tx.ExecContext(ctx, `UPDATE platform_subscriptions SET updated_at = statement_timestamp()
				WHERE provider_key = $1 AND subscription_id = $2`, provider, proof.SubscriptionID); err != nil {
				return PlatformSubscription{}, err
			}
		}
		return subscriptions.Read(ctx, tx, provider, proof.SubscriptionID)
	})
}

func advancePlatformSubscriptionPayment(ctx context.Context, tx *sql.Tx, provider string, proof VerifiedSubscriptionPayment,
	state subscriptions.PaymentState, start, end, at time.Time) (bool, error) {
	var subscriptionID string
	var previous subscriptions.Payment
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
	if previous.State != subscriptions.PaymentPaid && state == subscriptions.PaymentPaid && !proof.Reinstated {
		return false, ErrConflict
	}
	_, err := tx.ExecContext(ctx, `UPDATE platform_subscription_payments SET state = $3, updated_at = $4
		WHERE provider_key = $1 AND transaction_id = $2`, provider, proof.TransactionID, state, at)
	return err == nil, err
}

func subscriptionTimeValid(at time.Time) bool {
	return at.Year() >= 2000 && !at.After(time.Now().UTC().Add(15*time.Minute))
}

type subscriptionIdentity struct {
	provider, id, product, account, external string
}

func (i subscriptionIdentity) valid() bool {
	return ValidKey(i.provider, 24) && ValidKey(i.id, 64) && ValidKey(i.product, 64) &&
		(i.account == "" && ValidKey(i.external, 96) || i.external == "" && ValidKey(i.account, 64))
}

type retainedSubscription struct {
	account, product, currency string
	amount                     int64
	ownerHash                  []byte
	billingStatus              subscriptions.AgreementStatus
	billingUpdatedAt           *time.Time
}

func readRetainedSubscription(ctx context.Context, tx *sql.Tx, provider, id string) (retainedSubscription, error) {
	var previous retainedSubscription
	err := tx.QueryRowContext(ctx, `SELECT account_id, product_key, currency, amount, external_owner_hash, billing_status, billing_updated_at
		FROM platform_subscriptions WHERE provider_key = $1 AND subscription_id = $2 FOR UPDATE`, provider, id).
		Scan(&previous.account, &previous.product, &previous.currency, &previous.amount, &previous.ownerHash, &previous.billingStatus, &previous.billingUpdatedAt)
	return previous, err
}

func lockPlatformSubscription(ctx context.Context, tx *sql.Tx, proof subscriptionIdentity, plan PlatformSubscriptionPlan,
	expectedAccount string) (retainedSubscription, error) {
	if !proof.valid() {
		return retainedSubscription{}, ErrInvalid
	}
	row, err := readRetainedSubscription(ctx, tx, proof.provider, proof.id)
	if IsMissing(err) {
		if !plan.Valid() {
			return retainedSubscription{}, ErrSubscriptionPlanUnavailable
		}
		account, ownerErr := findLinkedSubscriptionOwner(ctx, tx, proof, expectedAccount)
		if ownerErr != nil {
			return retainedSubscription{}, ownerErr
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO platform_subscriptions
			(provider_key, subscription_id, account_id, product_key, external_owner_hash, currency, amount, entitlement, period_unit, period_count)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) ON CONFLICT (provider_key, subscription_id) DO NOTHING`,
			proof.provider, proof.id, account, proof.product, platformOwnerHash(proof.external), plan.Currency, plan.Amount,
			plan.Entitlement, plan.Period, plan.Frequency)
		if err != nil {
			return retainedSubscription{}, err
		}
		row, err = readRetainedSubscription(ctx, tx, proof.provider, proof.id)
	}
	if err != nil {
		return retainedSubscription{}, err
	}
	if expectedAccount != "" && expectedAccount != row.account {
		return retainedSubscription{}, ErrForbidden
	}
	if row.product != proof.product || !bytes.Equal(row.ownerHash, platformOwnerHash(proof.external)) ||
		proof.account != "" && row.account != proof.account {
		return retainedSubscription{}, ErrConflict
	}
	return row, nil
}

func findLinkedSubscriptionOwner(ctx context.Context, tx *sql.Tx, proof subscriptionIdentity, expectedAccount string) (string, error) {
	var account string
	var err error
	if proof.account != "" {
		err = tx.QueryRowContext(ctx, `SELECT id FROM accounts
			WHERE id = $1 AND deletion_requested_at IS NULL FOR NO KEY UPDATE`, proof.account).Scan(&account)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT a.id FROM accounts a JOIN platform_identities p ON p.account_id = a.id
			WHERE p.provider_key = $1 AND p.external_id = $2 AND a.deletion_requested_at IS NULL FOR NO KEY UPDATE OF a`,
			proof.provider, proof.external).Scan(&account)
		if err == nil {
			// A concurrent unlink takes the same account lock before removing
			// the binding. Read it again after acquiring the owner's lock.
			err = tx.QueryRowContext(ctx, `SELECT account_id FROM platform_identities WHERE provider_key = $1
				AND external_id = $2 AND account_id = $3`, proof.provider, proof.external, account).Scan(&account)
		}
	}
	if IsMissing(err) {
		return "", ErrSubscriptionOwnerUnavailable
	}
	if err != nil {
		return "", err
	}
	if expectedAccount != "" && account != expectedAccount {
		return "", ErrForbidden
	}
	return account, nil
}

// PlatformSubscriptionPlan returns the terms retained with an established
// agreement so historical settlement evidence stays checkable after a catalog edit.
func (s *Store) PlatformSubscriptionPlan(ctx context.Context, provider, subscriptionID string) (string, PlatformSubscriptionPlan, error) {
	if !ValidKey(provider, 24) || !ValidKey(subscriptionID, 64) {
		return "", PlatformSubscriptionPlan{}, ErrInvalid
	}
	var product string
	var plan PlatformSubscriptionPlan
	err := s.db.QueryRowContext(ctx, `SELECT product_key, currency, amount, entitlement, period_unit, period_count
		FROM platform_subscriptions WHERE provider_key = $1 AND subscription_id = $2`, provider, subscriptionID).
		Scan(&product, &plan.Currency, &plan.Amount, &plan.Entitlement, &plan.Period, &plan.Frequency)
	if IsMissing(err) {
		return "", PlatformSubscriptionPlan{}, ErrNotFound
	}
	return product, plan, err
}

// HasPlatformEntitlement authorizes the account against the current database
// clock and its settled, unrevoked payment intervals.
func (s *Store) HasPlatformEntitlement(ctx context.Context, account, entitlement string) (bool, error) {
	if !ValidKey(account, 64) || !ValidKey(entitlement, 64) {
		return false, ErrInvalid
	}
	return subscriptions.AccountHasAccess(ctx, s.db, account, entitlement)
}
