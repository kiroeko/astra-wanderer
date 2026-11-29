package subscriptions

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

// AgreementEvidence describes a provider agreement independently of any payment.
type AgreementEvidence struct {
	SubscriptionID, Product, AccountID, ExternalAccountID string
	Status                                                AgreementStatus
	UpdatedAt                                             time.Time
}

// ApplyAgreement records normalized agreement evidence. Only payment evidence
// can create or extend a paid interval.
func ApplyAgreement(ctx context.Context, db *sql.DB, provider string, plan Plan, proof AgreementEvidence) (View, error) {
	return transact(ctx, db, func(tx *sql.Tx) (View, error) {
		return ApplyAgreementTx(ctx, tx, provider, plan, proof, "")
	})
}

// ApplyAgreementTx joins the caller's transaction for authorized or audited operations.
func ApplyAgreementTx(ctx context.Context, tx *sql.Tx, provider string, plan Plan,
	proof AgreementEvidence, expectedAccount string) (View, error) {
	if proof.Status.Rank() == 0 || !validEvidenceTime(proof.UpdatedAt) {
		return View{}, ErrInvalid
	}
	binding := subscriptionIdentity{provider, proof.SubscriptionID, proof.Product, proof.AccountID, proof.ExternalAccountID}
	row, err := lockSubscription(ctx, tx, binding, plan, expectedAccount)
	if err != nil {
		return View{}, err
	}
	at := proof.UpdatedAt.UTC().Truncate(time.Microsecond)
	if row.billingUpdatedAt == nil || at.After(*row.billingUpdatedAt) ||
		at.Equal(*row.billingUpdatedAt) && proof.Status.Rank() > row.billingStatus.Rank() {
		if _, err := tx.ExecContext(ctx, `UPDATE platform_subscriptions SET billing_status = $3, billing_updated_at = $4,
			updated_at = statement_timestamp() WHERE provider_key = $1 AND subscription_id = $2`,
			provider, proof.SubscriptionID, proof.Status, at); err != nil {
			return View{}, err
		}
	}
	return Read(ctx, tx, provider, proof.SubscriptionID)
}

type subscriptionIdentity struct {
	provider, id, product, account, external string
}

func (i subscriptionIdentity) valid() bool {
	return keys.Valid(i.provider, 24) && keys.Valid(i.id, 64) && keys.Valid(i.product, 64) &&
		(i.account == "" && keys.Valid(i.external, 96) || i.external == "" && keys.Valid(i.account, 64))
}

type retainedSubscription struct {
	account, product, currency string
	amount                     int64
	ownerHash                  []byte
	billingStatus              AgreementStatus
	billingUpdatedAt           *time.Time
}

func readRetainedSubscription(ctx context.Context, tx *sql.Tx, provider, id string) (retainedSubscription, error) {
	var previous retainedSubscription
	err := tx.QueryRowContext(ctx, `SELECT account_id, product_key, currency, amount, external_owner_hash, billing_status, billing_updated_at
		FROM platform_subscriptions WHERE provider_key = $1 AND subscription_id = $2 FOR UPDATE`, provider, id).
		Scan(&previous.account, &previous.product, &previous.currency, &previous.amount, &previous.ownerHash, &previous.billingStatus, &previous.billingUpdatedAt)
	return previous, err
}

func lockSubscription(ctx context.Context, tx *sql.Tx, proof subscriptionIdentity, plan Plan,
	expectedAccount string) (retainedSubscription, error) {
	if !proof.valid() {
		return retainedSubscription{}, ErrInvalid
	}
	row, err := readRetainedSubscription(ctx, tx, proof.provider, proof.id)
	if errors.Is(err, sql.ErrNoRows) {
		if !plan.Valid() {
			return retainedSubscription{}, ErrPlanUnavailable
		}
		account, ownerErr := findLinkedSubscriptionOwner(ctx, tx, proof, expectedAccount)
		if ownerErr != nil {
			return retainedSubscription{}, ownerErr
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO platform_subscriptions
			(provider_key, subscription_id, account_id, product_key, external_owner_hash, currency, amount, entitlement, period_unit, period_count)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) ON CONFLICT (provider_key, subscription_id) DO NOTHING`,
			proof.provider, proof.id, account, proof.product, identity.ProviderOwnerHash(proof.external), plan.Currency, plan.Amount,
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
	if row.product != proof.product || !bytes.Equal(row.ownerHash, identity.ProviderOwnerHash(proof.external)) ||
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
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrOwnerUnavailable
	}
	if err != nil {
		return "", err
	}
	if expectedAccount != "" && account != expectedAccount {
		return "", ErrForbidden
	}
	return account, nil
}

// LinkedExternal returns the current provider binding and any retained product.
func LinkedExternal(ctx context.Context, db rowQuery, provider, subscription, account string) (string, string, error) {
	var external string
	err := db.QueryRowContext(ctx, `SELECT p.external_id FROM platform_identities p JOIN accounts a ON a.id = p.account_id
		WHERE p.provider_key = $1 AND p.account_id = $2 AND a.deletion_requested_at IS NULL`, provider, account).Scan(&external)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrOwnerUnavailable
	}
	if err != nil {
		return "", "", err
	}
	var owner, product string
	var hash []byte
	err = db.QueryRowContext(ctx, `SELECT account_id, product_key, external_owner_hash FROM platform_subscriptions
		WHERE provider_key = $1 AND subscription_id = $2`, provider, subscription).Scan(&owner, &product, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return external, "", nil
	}
	if err != nil {
		return "", "", err
	}
	if owner != account || !bytes.Equal(hash, identity.ProviderOwnerHash(external)) {
		return "", "", ErrForbidden
	}
	return external, product, nil
}
