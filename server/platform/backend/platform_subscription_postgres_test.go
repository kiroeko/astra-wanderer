package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/subscriptions"
)

var fixtureSubscriptionPlan = PlatformSubscriptionPlan{Currency: "USD", Amount: 299, Entitlement: "membership", Period: "month", Frequency: 1}

func TestPlatformSubscriptionCalendarEnd(t *testing.T) {
	for _, test := range []struct {
		start, end string
	}{
		{"2024-01-31T12:00:00Z", "2024-02-29T12:00:00Z"},
		{"2025-01-31T12:00:00Z", "2025-02-28T12:00:00Z"},
		{"2026-12-31T12:00:00Z", "2027-01-31T12:00:00Z"},
	} {
		start, err := time.Parse(time.RFC3339, test.start)
		if err != nil {
			t.Fatal(err)
		}
		if end := fixtureSubscriptionPlan.End(start).Format(time.RFC3339); end != test.end {
			t.Fatalf("period after %s ended at %s, wanted %s", test.start, end, test.end)
		}
	}
}

func TestPostgresPlatformSubscriptionPaymentsAndEntitlements(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	store, peer := testPostgresStore(t), testPostgresStore(t)
	owner, another := roomTestSession(t, ctx, store, Player, "game"), roomTestSession(t, ctx, store, Player, "game")
	provider := strings.ToLower(rand.Text()[:12])
	const external = "76561197972751825"
	if err := store.linkPlatform(ctx, owner.ID, provider, external); err != nil {
		t.Fatal(err)
	}
	anchor := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	agreement := VerifiedSubscriptionAgreement{
		SubscriptionID: "agreement-1", Product: "monthly", ExternalAccountID: external,
		Status: PlatformSubscriptionProcessing, UpdatedAt: anchor,
	}
	result, err := store.ApplyPlatformSubscriptionAgreement(ctx, provider, fixtureSubscriptionPlan, agreement)
	if err != nil || result.AccountID != owner.ID || result.Status != subscriptions.StatePending || result.Entitled {
		t.Fatalf("pending result %+v: %v", result, err)
	}
	has := func(account string, want bool) {
		t.Helper()
		got, err := store.HasPlatformEntitlement(ctx, account, fixtureSubscriptionPlan.Entitlement)
		if err != nil || got != want {
			t.Fatalf("entitlement = %v, want %v: %v", got, want, err)
		}
	}
	has(owner.ID, false)
	apply := func(store *Store, proof VerifiedSubscriptionPayment, want subscriptions.State, entitled bool) {
		t.Helper()
		result, err := store.ApplyPlatformSubscriptionPayment(ctx, provider, fixtureSubscriptionPlan, proof)
		if err != nil || result.AccountID != owner.ID || result.Status != want || result.Entitled != entitled {
			t.Fatalf("after %s %s got %+v, want %s/%v: %v", proof.TransactionID, proof.State, result, want, entitled, err)
		}
	}
	first := VerifiedSubscriptionPayment{
		SubscriptionID: agreement.SubscriptionID, TransactionID: "initial", Product: agreement.Product, ExternalAccountID: external,
		Amount: fixtureSubscriptionPlan.Amount, Currency: "USD", UpdatedAt: anchor.Add(time.Minute),
		PeriodStart: anchor.AddDate(0, 0, -20), PeriodEnd: fixtureSubscriptionPlan.End(anchor.AddDate(0, 0, -20)), State: PlatformOrderPaid,
	}
	apply(store, first, subscriptions.StateActive, true)
	has(owner.ID, true)
	has(another.ID, false)
	second := first
	second.TransactionID = "renewal"
	second.UpdatedAt = anchor.Add(2 * time.Minute)
	second.PeriodStart = anchor.AddDate(0, 0, -1)
	second.PeriodEnd = fixtureSubscriptionPlan.End(second.PeriodStart)
	var group sync.WaitGroup
	errs := make(chan error, 2)
	for _, host := range []*Store{store, peer} {
		group.Go(func() {
			_, err := host.ApplyPlatformSubscriptionPayment(ctx, provider, fixtureSubscriptionPlan, second)
			errs <- err
		})
	}
	group.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	cancelled := agreement
	cancelled.Status, cancelled.UpdatedAt = PlatformSubscriptionCanceled, anchor.Add(3*time.Minute)
	result, err = peer.ApplyPlatformSubscriptionAgreement(ctx, provider, fixtureSubscriptionPlan, cancelled)
	if err != nil || result.Status != subscriptions.StateCanceled || !result.Entitled ||
		result.CurrentPeriodEnd == nil || !result.CurrentPeriodEnd.Equal(second.PeriodEnd) {
		t.Fatalf("normal cancellation shortened paid interval: %+v %v", result, err)
	}
	agreement.Status = PlatformSubscriptionActive
	result, err = store.ApplyPlatformSubscriptionAgreement(ctx, provider, fixtureSubscriptionPlan, agreement)
	if err != nil || result.BillingStatus != PlatformSubscriptionCanceled {
		t.Fatalf("old billing state overrode cancellation: %+v %v", result, err)
	}
	firstRefund := first
	firstRefund.State, firstRefund.UpdatedAt = PlatformOrderRefunded, anchor.Add(4*time.Minute)
	apply(peer, firstRefund, subscriptions.StateCanceled, true)
	secondRefund := second
	secondRefund.State, secondRefund.UpdatedAt = PlatformOrderChargedBack, anchor.Add(5*time.Minute)
	apply(store, secondRefund, subscriptions.StateRevoked, false)
	apply(peer, second, subscriptions.StateRevoked, false)
	has(owner.ID, false)
	second.UpdatedAt = secondRefund.UpdatedAt
	apply(peer, second, subscriptions.StateRevoked, false)
	second.UpdatedAt = second.UpdatedAt.Add(time.Minute)
	if _, err := store.ApplyPlatformSubscriptionPayment(ctx, provider, fixtureSubscriptionPlan, second); !errors.Is(err, ErrConflict) {
		t.Fatalf("ordinary later paid observation overturned a chargeback: %v", err)
	}
	second.Reinstated = true
	apply(store, second, subscriptions.StateCanceled, true)
	has(owner.ID, true)
	incorrect := second
	incorrect.Amount++
	if _, err := peer.ApplyPlatformSubscriptionPayment(ctx, provider, fixtureSubscriptionPlan, incorrect); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed settled amount: %v", err)
	}
	incorrect = second
	incorrect.SubscriptionID = "another-agreement"
	if _, err := peer.ApplyPlatformSubscriptionPayment(ctx, provider, fixtureSubscriptionPlan, incorrect); !errors.Is(err, ErrConflict) {
		t.Fatalf("transaction replay under a second agreement: %v", err)
	}
	chargebackFirst := first
	chargebackFirst.SubscriptionID, chargebackFirst.TransactionID = "refund-first", "unknown-first-payment"
	chargebackFirst.State, chargebackFirst.UpdatedAt = PlatformOrderRefunded, anchor.Add(6*time.Minute)
	apply(store, chargebackFirst, subscriptions.StateRevoked, false)
	chargebackFirst.State, chargebackFirst.UpdatedAt = PlatformOrderPaid, anchor
	apply(peer, chargebackFirst, subscriptions.StateRevoked, false)
	expired := first
	expired.SubscriptionID, expired.TransactionID = "expired", "historical-payment"
	expired.PeriodStart, expired.PeriodEnd = anchor.AddDate(0, -2, 0), anchor.AddDate(0, -1, 0)
	apply(store, expired, subscriptions.StateExpired, false)
	future := first
	future.SubscriptionID, future.TransactionID = "future", "future-payment"
	future.PeriodStart, future.PeriodEnd = anchor.AddDate(0, 0, 1), anchor.AddDate(0, 1, 1)
	apply(store, future, subscriptions.StatePending, false)

	// Removing/replacing the balance owner's platform identity cannot change
	// where a trusted late processor applies the original charge reversal.
	if _, err := store.db.ExecContext(ctx, `DELETE FROM platform_identities WHERE provider_key = $1 AND account_id = $2`, provider, owner.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.linkPlatform(ctx, another.ID, provider, external); err != nil {
		t.Fatal(err)
	}
	secondRefund.UpdatedAt = anchor.Add(7 * time.Minute)
	apply(peer, secondRefund, subscriptions.StateRevoked, false)
	has(owner.ID, false)
	has(another.ID, false)
	purchaseRows, err := subscriptions.RecentPayments(ctx, store.db, provider, agreement.SubscriptionID, 100)
	if err != nil || len(purchaseRows) != 2 {
		t.Fatalf("charge duplicate or absent: %+v %v", purchaseRows, err)
	}
	if sku, got, err := store.PlatformSubscriptionPlan(ctx, provider, agreement.SubscriptionID); err != nil || sku != agreement.Product || got != fixtureSubscriptionPlan {
		t.Fatalf("frozen plan lookup: %s %+v %v", sku, got, err)
	}
}

type agreementTestProvider struct {
	mu              sync.Mutex
	proof           VerifiedSubscriptionAgreement
	verifications   int
	cancellations   int
	loseCancelReply bool
}

func (p *agreementTestProvider) VerifySubscriptionAgreement(_ context.Context, external, id string) (VerifiedSubscriptionAgreement, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.verifications++
	if p.proof.ExternalAccountID != external || p.proof.SubscriptionID != id {
		return VerifiedSubscriptionAgreement{}, ErrNotFound
	}
	p.proof.UpdatedAt = time.Now().UTC()
	return p.proof, nil
}

func (p *agreementTestProvider) CancelSubscriptionAgreement(_ context.Context, external, id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.proof.ExternalAccountID != external || p.proof.SubscriptionID != id {
		return ErrNotFound
	}
	p.proof.Status = PlatformSubscriptionCanceled
	p.cancellations++
	if p.loseCancelReply {
		p.loseCancelReply = false
		return errPlatformUnavailable
	}
	return nil
}

func TestPostgresPlatformSubscriptionPlayerOperatorAndRefresh(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	store, peer := testPostgresStore(t), testPostgresStore(t)
	left, right := operatorTestHost(t, store, nil), operatorTestHost(t, peer, nil)
	a, b := left.Config.Handler.(*API), right.Config.Handler.(*API)
	user, unrelated := roomTestSession(t, ctx, store, Player, "game"), roomTestSession(t, ctx, store, Player, "game")
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	provider := strings.ToLower(rand.Text()[:12])
	api := &agreementTestProvider{proof: VerifiedSubscriptionAgreement{
		SubscriptionID: "agreement", Product: "monthly", ExternalAccountID: "76561197972751825",
		Status: PlatformSubscriptionActive,
	}, loseCancelReply: true}
	config := PlatformConfig{Key: provider, AgreementProvider: api, Subscriptions: map[string]PlatformSubscriptionPlan{"monthly": fixtureSubscriptionPlan}}
	for _, app := range []*API{a, b} {
		if err := app.registerPlatforms([]PlatformConfig{config}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.linkPlatform(ctx, user.ID, provider, api.proof.ExternalAccountID); err != nil {
		t.Fatal(err)
	}
	path := "/v1/platforms/" + provider + "/subscriptions/" + api.proof.SubscriptionID
	operator := "/v1/admin/platform-subscriptions"
	roomTestRequest(t, ctx, right, http.MethodGet, "/v1/subscriptions", "", "", 401, nil)
	roomTestRequest(t, ctx, right, http.MethodPost, path+"/sync", unrelated.AccessToken, "", 403, nil)
	var current PlatformSubscription
	roomTestRequest(t, ctx, left, http.MethodPost, path+"/sync", user.AccessToken, "", 200, &current)
	if current.Entitled || current.Status != subscriptions.StatePending || current.AccountID != user.ID {
		t.Fatalf("agreement alone gave access: %+v", current)
	}
	now := time.Now().UTC()
	payment := VerifiedSubscriptionPayment{
		SubscriptionID: api.proof.SubscriptionID, TransactionID: "charge", Product: api.proof.Product, Currency: "USD",
		Amount: fixtureSubscriptionPlan.Amount, ExternalAccountID: api.proof.ExternalAccountID, State: PlatformOrderPaid,
		UpdatedAt: now, PeriodStart: now.AddDate(0, 0, -2), PeriodEnd: now.AddDate(0, 0, 28),
	}
	if _, err := store.ApplyPlatformSubscriptionPayment(ctx, provider, fixtureSubscriptionPlan, payment); err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, left, http.MethodPost, path+"/cancel", user.AccessToken, "", 200, &current)
	roomTestRequest(t, ctx, right, http.MethodPost, path+"/cancel", user.AccessToken, "", 200, &current)
	api.mu.Lock()
	cancellations := api.cancellations
	api.mu.Unlock()
	if !current.Entitled || current.Status != subscriptions.StateCanceled || cancellations != 1 {
		t.Fatalf("repeat cancel or changed paid access: %+v, cancellations=%d", current, cancellations)
	}
	var page platformSubscriptionPage
	roomTestRequest(t, ctx, right, http.MethodGet, "/v1/subscriptions", user.AccessToken, "", 200, &page)
	if len(page.Subscriptions) != 1 || !page.Subscriptions[0].Entitled {
		t.Fatalf("owner cannot list paid access: %+v", page)
	}
	roomTestRequest(t, ctx, right, http.MethodGet, "/v1/subscriptions", unrelated.AccessToken, "", 200, &page)
	if len(page.Subscriptions) != 0 {
		t.Fatal("other player's subscriptions escaped")
	}
	roomTestRequest(t, ctx, right, http.MethodGet, operator, user.AccessToken, "", 403, nil)
	roomTestRequest(t, ctx, right, http.MethodGet, operator+"?provider="+provider+"&status=canceled", admin.AccessToken, "", 200, &page)
	if len(page.Subscriptions) != 1 || page.Subscriptions[0].AccountID != user.ID {
		t.Fatalf("filtered operator list: %+v", page)
	}
	var detail operatorSubscriptionDetail
	detailPath := operator + "/" + provider + "/" + api.proof.SubscriptionID
	roomTestRequest(t, ctx, left, http.MethodGet, detailPath, admin.AccessToken, "", 200, &detail)
	if !detail.ReconciliationAvailable || len(detail.Payments) != 1 || detail.Payments[0].TransactionID != payment.TransactionID {
		t.Fatalf("operator detail: %+v", detail)
	}
	// Both hosts refresh the same due agreement. Only the winner calls the provider.
	api.mu.Lock()
	api.proof.Status = PlatformSubscriptionActive
	before := api.verifications
	api.mu.Unlock()
	var group sync.WaitGroup
	results := make(chan error, 2)
	for _, host := range []*API{a, b} {
		group.Go(func() { results <- host.RefreshDuePlatformSubscriptionAgreements(ctx, provider) })
	}
	group.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	api.mu.Lock()
	observed := api.verifications - before
	api.mu.Unlock()
	if observed != 1 {
		t.Fatalf("two hosts made %d agreement refreshes", observed)
	}
	roomTestRequest(t, ctx, right, http.MethodGet, detailPath, admin.AccessToken, "", 200, &detail)
	if detail.BillingStatus != PlatformSubscriptionActive || !detail.Entitled {
		t.Fatalf("background reconcile failed: %+v", detail)
	}

	api.mu.Lock()
	api.proof.Status = PlatformSubscriptionCanceled
	before = api.verifications
	api.mu.Unlock()
	reconcile := func(host *httptest.Server, reason string, status int) PlatformSubscription {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, host.URL+detailPath+"/reconcile",
			strings.NewReader(fmt.Sprintf(`{"reason":%q}`, reason)))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+admin.AccessToken)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Idempotency-Key", "audit-renewal")
		response, err := host.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != status {
			t.Fatalf("audited reconcile status = %d, want %d", response.StatusCode, status)
		}
		var out PlatformSubscription
		if status == http.StatusOK {
			if err := json.NewDecoder(response.Body).Decode(&out); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	first := reconcile(left, "Confirm Steam cancellation", http.StatusOK)
	repeated := reconcile(right, "Confirm Steam cancellation", http.StatusOK)
	reconcile(right, "Different audit reason", http.StatusConflict)
	api.mu.Lock()
	reconcileCalls := api.verifications - before
	api.mu.Unlock()
	if first.BillingStatus != PlatformSubscriptionCanceled || !first.Entitled ||
		!first.UpdatedAt.Equal(repeated.UpdatedAt) || reconcileCalls != 1 {
		t.Fatalf("operator retry reverified or changed the result: %+v, %+v, calls=%d", first, repeated, reconcileCalls)
	}
	var audits int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM audit_log WHERE actor_id = $1
		AND action = 'reconcile_platform_subscription' AND target = $2`, admin.ID, provider+"/"+api.proof.SubscriptionID).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("expected one audit for cross-host reconcile: %d, %v", audits, err)
	}
	export, err := store.ExportAccount(ctx, user.ID, nil)
	if err != nil || len(export.PlatformSubscriptions) != 1 || len(export.SubscriptionPayments) != 1 ||
		strings.Contains(string(export.PlatformSubscriptions[0]), "external_owner_hash") {
		t.Fatalf("subscription export leaked data or omitted a receipt: %v", err)
	}
	export, err = store.ExportAccount(ctx, unrelated.ID, nil)
	if err != nil || len(export.PlatformSubscriptions) != 0 || len(export.SubscriptionPayments) != 0 {
		t.Fatalf("unrelated account export included subscription data: %v", err)
	}
}
