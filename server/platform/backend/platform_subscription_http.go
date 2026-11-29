package backend

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/subscriptions"
)

type platformSubscriptionPage struct {
	Subscriptions []PlatformSubscription `json:"subscriptions"`
	Next          string                 `json:"next,omitempty"`
}

type operatorSubscriptionDetail struct {
	PlatformSubscription
	Payments                []subscriptions.Payment `json:"payments"`
	ReconciliationAvailable bool                    `json:"reconciliation_available,omitempty"`
}

var errPlatformCancellationPending = &HTTPError{Status: http.StatusConflict, Code: "platform_subscription_cancel_pending"}

func (a *API) registerSubscriptionRoutes() {
	a.Protect("GET /v1/subscriptions", a.listPlayerSubscriptions)
	const player = "/v1/platforms/{provider}/subscriptions/{subscription}"
	a.Protect("POST "+player+"/sync", a.syncPlayerSubscription)
	a.Protect("POST "+player+"/cancel", a.cancelPlayerSubscription)
	const operator = "/v1/admin/platform-subscriptions"
	a.operator("GET "+operator, "purchases.read", a.listOperatorSubscriptions)
	a.operator("GET "+operator+"/{provider}/{subscription}", "purchases.read", a.operatorSubscriptionDetail)
	a.operator("POST "+operator+"/{provider}/{subscription}/reconcile", reconcilePlatformPurchasePermission, a.reconcileOperatorSubscription)
}

func (a *API) listPlayerSubscriptions(w http.ResponseWriter, r *http.Request, account Identity) error {
	page, err := a.queryPlatformSubscriptions(r, account.ID)
	return Respond(w, page, err)
}

func (a *API) listOperatorSubscriptions(w http.ResponseWriter, r *http.Request, _ Identity) error {
	page, err := a.queryPlatformSubscriptions(r, "")
	return Respond(w, page, err)
}

func (a *API) queryPlatformSubscriptions(r *http.Request, account string) (platformSubscriptionPage, error) {
	fields := []string{"provider", "status"}
	if account == "" {
		fields = append(fields, "account_id")
	}
	query, limit, err := keysetPageQuery(r, fields...)
	if err != nil {
		return platformSubscriptionPage{}, err
	}
	if account == "" {
		account = query.Get("account_id")
	}
	filter := subscriptions.Filter{Provider: query.Get("provider"), Account: account, Status: subscriptions.State(query.Get("status"))}
	if filter.Provider != "" && !ValidKey(filter.Provider, 24) ||
		filter.Account != "" && !ValidKey(filter.Account, 64) || filter.Status != "" && !filter.Status.Valid() {
		return platformSubscriptionPage{}, ErrInvalid
	}
	scope := strings.Join([]string{"platform-subscriptions", r.URL.Path, filter.Provider, filter.Account, string(filter.Status)}, "|")
	after, err := parseSubscriptionPosition(scope, query.Get("after"))
	if err != nil {
		return platformSubscriptionPage{}, err
	}
	entries, more, err := subscriptions.List(r.Context(), a.store.db, filter, after, limit)
	if err != nil {
		return platformSubscriptionPage{}, err
	}
	page := platformSubscriptionPage{Subscriptions: entries}
	if more {
		last := entries[len(entries)-1]
		payload := strings.Join([]string{last.CreatedAt.UTC().Format(time.RFC3339Nano), last.Provider, last.SubscriptionID}, "|")
		page.Next = keysetCursor(scope, hex.EncodeToString([]byte(payload)))
	}
	return page, nil
}

func parseSubscriptionPosition(scope, cursor string) (subscriptions.Position, error) {
	const maxBytes = 2 * (len("2006-01-02T15:04:05.999999999Z") + 24 + 64 + 2)
	encoded, err := parseKeysetCursorWithLimit(scope, cursor, maxBytes)
	if err != nil || encoded == "" {
		return subscriptions.Position{}, err
	}
	decoded, err := hex.DecodeString(encoded)
	if err != nil || hex.EncodeToString(decoded) != encoded {
		return subscriptions.Position{}, ErrInvalid
	}
	parts := strings.Split(string(decoded), "|")
	if len(parts) != 3 || !ValidKey(parts[1], 24) || !ValidKey(parts[2], 64) {
		return subscriptions.Position{}, ErrInvalid
	}
	at, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil || at.UTC().Format(time.RFC3339Nano) != parts[0] {
		return subscriptions.Position{}, ErrInvalid
	}
	return subscriptions.Position{CreatedAt: at, Provider: parts[1], Subscription: parts[2]}, nil
}

func (a *API) syncPlayerSubscription(w http.ResponseWriter, r *http.Request, actor Identity) error {
	provider, id, err := subscriptionPath(r)
	if err != nil {
		return err
	}
	config := a.platforms[provider]
	proof, err := fetchPlatformAgreement(r.Context(), a.store.db, config, provider, id, actor.ID)
	if err != nil {
		return err
	}
	current, err := a.applyPlayerSubscriptionAgreement(r, config, actor, proof)
	return Respond(w, current, subscriptionHTTPError(err))
}

func (a *API) applyPlayerSubscriptionAgreement(r *http.Request, config PlatformConfig, actor Identity,
	proof VerifiedSubscriptionAgreement) (PlatformSubscription, error) {
	ctx := r.Context()
	access, err := requestBearerHash(r)
	if err != nil {
		return PlatformSubscription{}, err
	}
	return InTx(ctx, a.store, func(tx *sql.Tx) (PlatformSubscription, error) {
		if err := lockAccounts(ctx, tx, actor.ID); err != nil {
			return PlatformSubscription{}, err
		}
		if err := lockAccessSession(ctx, tx, actor, access); err != nil {
			return PlatformSubscription{}, err
		}
		external, _, err := linkedSubscriptionExternal(ctx, tx, config.Key, proof.SubscriptionID, actor.ID)
		if err != nil {
			return PlatformSubscription{}, err
		}
		if proof.ExternalAccountID != external {
			return PlatformSubscription{}, ErrForbidden
		}
		return applyPlatformAgreement(ctx, tx, config.Key, config.Subscriptions[proof.Product], proof, actor.ID)
	})
}

func (a *API) cancelPlayerSubscription(w http.ResponseWriter, r *http.Request, actor Identity) error {
	provider, id, err := subscriptionPath(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	config := a.platforms[provider]
	proof, err := fetchPlatformAgreement(ctx, a.store.db, config, provider, id, actor.ID)
	if err != nil {
		return err
	}
	current, err := a.applyPlayerSubscriptionAgreement(r, config, actor, proof)
	if err != nil {
		return subscriptionHTTPError(err)
	}
	if current.BillingStatus == PlatformSubscriptionCanceled {
		return Respond(w, current, nil)
	}
	cancelErr := config.AgreementProvider.CancelSubscriptionAgreement(ctx, proof.ExternalAccountID, id)
	// Verify the provider's state after cancellation, including responses lost
	// after Steam accepted the request or another device canceled first.
	fresh, err := fetchPlatformAgreement(ctx, a.store.db, config, provider, id, actor.ID)
	if err != nil {
		if cancelErr != nil {
			return cancelErr
		}
		return err
	}
	if fresh.Status != PlatformSubscriptionCanceled {
		if cancelErr != nil {
			return cancelErr
		}
		return errPlatformCancellationPending
	}
	current, err = a.applyPlayerSubscriptionAgreement(r, config, actor, fresh)
	if err == nil && current.BillingStatus != PlatformSubscriptionCanceled {
		return errPlatformCancellationPending
	}
	return Respond(w, current, subscriptionHTTPError(err))
}

func (a *API) operatorSubscriptionDetail(w http.ResponseWriter, r *http.Request, _ Identity) error {
	provider, id, err := subscriptionPath(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	current, err := subscriptions.Read(ctx, a.store.db, provider, id)
	if IsMissing(err) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	detail := operatorSubscriptionDetail{PlatformSubscription: current}
	if a.platforms[provider].AgreementProvider != nil {
		_, _, err := linkedSubscriptionExternal(ctx, a.store.db, provider, id, current.AccountID)
		if err != nil && !errors.Is(err, ErrSubscriptionOwnerUnavailable) && !errors.Is(err, ErrForbidden) {
			return err
		}
		detail.ReconciliationAvailable = err == nil
	}
	detail.Payments, err = subscriptions.RecentPayments(ctx, a.store.db, provider, id, 100)
	return Respond(w, detail, err)
}

func (a *API) reconcileOperatorSubscription(w http.ResponseWriter, r *http.Request, actor Identity) error {
	provider, id, err := subscriptionPath(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	if err := a.authorizeOperator(ctx, actor, "purchases.read"); err != nil {
		return err
	}
	var input struct {
		Reason string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	access, err := requestBearerHash(r)
	if err != nil {
		return err
	}
	config := a.platforms[provider]
	current, err := recordOperatorChange(ctx, a.store, actor, reconcilePlatformPurchasePermission,
		r.Header.Get("Idempotency-Key"), "reconcile_platform_subscription", provider+"/"+id, input.Reason, nil,
		func(tx *sql.Tx) (PlatformSubscription, error) {
			data, err := subscriptions.Read(ctx, tx, provider, id)
			if IsMissing(err) {
				return PlatformSubscription{}, ErrNotFound
			}
			if err != nil {
				return PlatformSubscription{}, err
			}
			proof, err := fetchPlatformAgreement(ctx, tx, config, provider, id, data.AccountID)
			if err != nil {
				return PlatformSubscription{}, err
			}
			return applyPlatformAgreement(ctx, tx, provider, config.Subscriptions[proof.Product], proof, data.AccountID)
		}, func(tx *sql.Tx) error {
			if err := requireOperatorPermissions(ctx, tx, actor, "purchases.read"); err != nil {
				return err
			}
			return lockAccessSession(ctx, tx, actor, access)
		})
	return Respond(w, current, subscriptionHTTPError(err))
}

func subscriptionPath(r *http.Request) (string, string, error) {
	provider, id := r.PathValue("provider"), r.PathValue("subscription")
	if !ValidKey(provider, 24) || !ValidKey(id, 64) || r.URL.RawQuery != "" {
		return "", "", ErrInvalid
	}
	return provider, id, nil
}

func subscriptionHTTPError(err error) error {
	switch {
	case errors.Is(err, ErrSubscriptionOwnerUnavailable):
		return ErrForbidden
	case errors.Is(err, ErrSubscriptionPlanUnavailable):
		return ErrNotFound
	default:
		return err
	}
}

func fetchPlatformAgreement(ctx context.Context, db rowQuery, config PlatformConfig, provider, subscription, account string) (VerifiedSubscriptionAgreement, error) {
	if config.AgreementProvider == nil {
		return VerifiedSubscriptionAgreement{}, errPlatformUnavailable
	}
	external, product, err := linkedSubscriptionExternal(ctx, db, provider, subscription, account)
	if err != nil {
		return VerifiedSubscriptionAgreement{}, subscriptionHTTPError(err)
	}
	return verifyPlatformAgreement(ctx, config.AgreementProvider, external, subscription, product)
}

func verifyPlatformAgreement(ctx context.Context, operator PlatformAgreementProvider, external, subscription, product string) (VerifiedSubscriptionAgreement, error) {
	request, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	proof, err := operator.VerifySubscriptionAgreement(request, external, subscription)
	if err != nil {
		return VerifiedSubscriptionAgreement{}, err
	}
	if proof.SubscriptionID != subscription || proof.AccountID != "" || proof.ExternalAccountID != external ||
		product != "" && proof.Product != product {
		return VerifiedSubscriptionAgreement{}, ErrForbidden
	}
	return proof, nil
}

func linkedSubscriptionExternal(ctx context.Context, db rowQuery, provider, subscription, account string) (string, string, error) {
	var external string
	err := db.QueryRowContext(ctx, `SELECT p.external_id FROM platform_identities p JOIN accounts a ON a.id = p.account_id
		WHERE p.provider_key = $1 AND p.account_id = $2 AND a.deletion_requested_at IS NULL`, provider, account).Scan(&external)
	if IsMissing(err) {
		return "", "", ErrSubscriptionOwnerUnavailable
	}
	if err != nil {
		return "", "", err
	}
	var owner, product string
	var hash []byte
	err = db.QueryRowContext(ctx, `SELECT account_id, product_key, external_owner_hash FROM platform_subscriptions
		WHERE provider_key = $1 AND subscription_id = $2`, provider, subscription).Scan(&owner, &product, &hash)
	if IsMissing(err) {
		return external, "", nil
	}
	if err != nil {
		return "", "", err
	}
	if owner != account || !bytes.Equal(hash, platformOwnerHash(external)) {
		return "", "", ErrForbidden
	}
	return external, product, nil
}
