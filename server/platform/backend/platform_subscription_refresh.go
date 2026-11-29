package backend

import (
	"bytes"
	"context"
	"errors"
	"time"
)

// RefreshDuePlatformSubscriptionAgreements processes the next due agreement.
// Payment reconciliation is independent, so provider-side cancellation can
// be seen even when no new charge is reported.
func (a *API) RefreshDuePlatformSubscriptionAgreements(ctx context.Context, provider string) error {
	config := a.platforms[provider]
	if config.AgreementProvider == nil {
		return nil
	}
	var id, product, external string
	var hash []byte
	var lease time.Time
	err := a.store.db.QueryRowContext(ctx, `WITH next AS (
		SELECT s.subscription_id, p.external_id
		FROM platform_subscriptions s JOIN platform_identities p USING (provider_key, account_id)
		JOIN accounts a ON a.id = s.account_id AND a.deletion_requested_at IS NULL
		WHERE s.provider_key = $1 AND octet_length(s.external_owner_hash) = 32
			AND s.agreement_check_due_at <= statement_timestamp()
		ORDER BY s.agreement_check_due_at, s.subscription_id
		LIMIT 1 FOR UPDATE OF s SKIP LOCKED
	) UPDATE platform_subscriptions s SET agreement_check_due_at = statement_timestamp() + interval '1 minute'
	FROM next WHERE s.provider_key = $1 AND s.subscription_id = next.subscription_id
	RETURNING s.subscription_id, s.product_key, next.external_id, s.external_owner_hash, s.agreement_check_due_at`, provider).
		Scan(&id, &product, &external, &hash, &lease)
	if IsMissing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	// An agreement stays with its original owner after unlink. A new binding
	// must never be used to read or change the old provider account.
	nextMinutes := 60
	if bytes.Equal(hash, platformOwnerHash(external)) {
		proof, verificationErr := verifyPlatformAgreement(ctx, config.AgreementProvider, external, id, product)
		if verificationErr == nil {
			_, verificationErr = a.store.ApplyPlatformSubscriptionAgreement(ctx, provider, config.Subscriptions[product], proof)
		}
		switch {
		case verificationErr == nil:
			nextMinutes = 15
		case errors.Is(verificationErr, ErrNotFound):
			// The provider can omit retired agreements. A missing row does
			// not by itself revoke independently verified paid time.
		default:
			nextMinutes = 2
			err = verificationErr
		}
	}
	_, scheduleErr := a.store.db.ExecContext(ctx, `UPDATE platform_subscriptions
		SET agreement_check_due_at = statement_timestamp() + ($4::integer * interval '1 minute')
		WHERE provider_key = $1 AND subscription_id = $2 AND agreement_check_due_at = $3`, provider, id, lease, nextMinutes)
	return errors.Join(err, scheduleErr)
}
