package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/commerce"
)

type fixtureSettlementReport struct {
	entries      []PlatformSettlementEntry
	err          error
	requestTimes []time.Time
}

func (f *fixtureSettlementReport) PullPlatformSettlement(_ context.Context, since time.Time) (PlatformSettlementPage, error) {
	f.requestTimes = append(f.requestTimes, since)
	return PlatformSettlementPage{Entries: f.entries}, f.err
}

func TestPostgresPlatformReportRetainsCorrectionsAndRecoversAcrossHosts(t *testing.T) {
	ctx := t.Context()
	store, peer := testPostgresStore(t), testPostgresStore(t)
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	player := roomTestSession(t, ctx, store, Player, "game")
	const owner = "steam-owner"
	provider := "report-" + rand.Text()[:16]
	if err := store.linkPlatform(ctx, player.ID, provider, owner); err != nil {
		t.Fatal(err)
	}
	character, err := store.CreateCharacter(ctx, player.ID, "Report buyer", "test", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	plan := PlatformSubscriptionPlan{Currency: "USD", Amount: 199, Entitlement: "expedition_member", Period: "month", Frequency: 1}
	report := &fixtureSettlementReport{}
	config := PlatformConfig{Key: provider, CommerceScope: "481", Products: map[string]PlatformProduct{"pack": {Currency: "USD", Amount: 99, Gold: 25}},
		PurchaseVerifier: purchaseOnlyVerifier{owner: player.ID}, Subscriptions: map[string]PlatformSubscriptionPlan{"recurring": plan},
		Report: PlatformReportConfig{Provider: report, StartAt: now.Add(-time.Hour)}}
	first, second := operatorTestHost(t, store, nil, config), operatorTestHost(t, peer, nil, config)
	if _, err := InTx(ctx, peer, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, commerce.BindScopeTx(ctx, tx, provider, "other_app")
	}); err == nil {
		t.Fatal("another app reused the commerce namespace")
	}
	purchase := VerifiedPurchase{Order: "order-1", ExternalAccountID: owner, Product: "pack", Currency: "USD", Amount: 99}
	if _, err := store.purchases.ApplyVerified(ctx, purchaseProvider(config), purchase, player.ID, character.ID); err != nil {
		t.Fatal(err)
	}
	proof := VerifiedSubscriptionPayment{SubscriptionID: "agreement", TransactionID: "subscription-charge", Product: "recurring", ExternalAccountID: owner,
		Currency: "USD", Amount: 199, PeriodStart: now.Add(-time.Hour), UpdatedAt: now, State: PlatformOrderPaid}
	unconfirmed := PlatformSettlementEntry{TransactionID: "order-charge", OrderID: purchase.Order, Status: "PartialRefund", UpdatedAt: now, Unsupported: true}
	initial := PlatformSettlementEntry{TransactionID: proof.TransactionID, SubscriptionID: proof.SubscriptionID, Status: "Succeeded", UpdatedAt: now, Payment: &proof}
	report.entries = []PlatformSettlementEntry{unconfirmed, initial, initial}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO platform_report_sources(provider_key,cursor_at,claim,lease_until)
		VALUES($1,$2,$3,statement_timestamp()+interval '45 seconds')`, provider, config.Report.StartAt, rand.Text()); err != nil {
		t.Fatal(err)
	}
	if err := peer.reports.Pull(ctx, reportSource(config)); err != nil || len(report.requestTimes) != 0 {
		t.Fatalf("peer pulled during an active lease: %v %v", report.requestTimes, err)
	}
	makeDue := func() {
		t.Helper()
		if _, err := store.db.ExecContext(ctx, `UPDATE platform_report_sources SET next_poll_at='-infinity',lease_until='-infinity' WHERE provider_key=$1`, provider); err != nil {
			t.Fatal(err)
		}
	}
	makeDue()
	if err := peer.reports.Pull(ctx, reportSource(config)); err != nil {
		t.Fatal(err)
	}
	if err := store.reports.Deliver(ctx, reportSource(config)); err != nil {
		t.Fatal(err)
	}
	const issuesPath = "/v1/admin/platform-reconciliation/issues"
	var issues struct{ Issues []operatorReportIssue }
	roomTestRequest(t, ctx, second, http.MethodGet, issuesPath+"?status=open&provider="+provider, admin.AccessToken, "", http.StatusOK, &issues)
	if len(issues.Issues) != 1 || issues.Issues[0].Outcome != "unsupported" {
		t.Fatalf("unconfirmed evidence should be visible: %+v", issues.Issues)
	}
	issueID := issues.Issues[0].ID
	const retryKey = "queue-payment-check"
	for _, host := range []*httptest.Server{first, second} {
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, host.URL+issuesPath+"/"+issueID+"/retry",
			strings.NewReader(`{"reason":"Verify disputed report line"}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+admin.AccessToken)
		request.Header.Set("Idempotency-Key", retryKey)
		request.Header.Set("Content-Type", "application/json")
		reply, err := host.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		var out operatorReportRetry
		decodeErr := json.NewDecoder(reply.Body).Decode(&out)
		reply.Body.Close()
		if reply.StatusCode != http.StatusOK || decodeErr != nil || out.ID != issueID || !out.Queued {
			t.Fatalf("retry response: %d %+v %v", reply.StatusCode, out, decodeErr)
		}
	}
	if err := peer.reports.Deliver(ctx, reportSource(config)); err != nil {
		t.Fatal(err)
	}

	corrected := unconfirmed
	corrected.Unsupported = false
	corrected.Order = &VerifiedPlatformOrder{Purchase: purchase, State: PlatformOrderRefunded}
	canceledAt := now.Add(time.Second)
	canceled := PlatformSettlementEntry{TransactionID: proof.TransactionID, SubscriptionID: proof.SubscriptionID, Status: "Failed", UpdatedAt: canceledAt,
		Agreement: &VerifiedSubscriptionAgreement{SubscriptionID: proof.SubscriptionID, ExternalAccountID: owner, Status: PlatformSubscriptionCanceled, UpdatedAt: canceledAt}}
	report.entries = []PlatformSettlementEntry{corrected, unconfirmed, canceled, initial}
	makeDue()
	if err := store.reports.Pull(ctx, reportSource(config)); err != nil {
		t.Fatal(err)
	}
	if err := peer.reports.Deliver(ctx, reportSource(config)); err != nil {
		t.Fatal(err)
	}
	inventory, err := store.Inventory(ctx, player.ID, character.ID)
	if err != nil || inventory.Currencies[GoldCurrency] != 0 {
		t.Fatalf("corrected refund did not recover assets: %+v %v", inventory, err)
	}
	var subscriptions platformSubscriptionPage
	roomTestRequest(t, ctx, first, http.MethodGet, "/v1/subscriptions", player.AccessToken, "", http.StatusOK, &subscriptions)
	if len(subscriptions.Subscriptions) != 1 || !subscriptions.Subscriptions[0].Entitled ||
		subscriptions.Subscriptions[0].BillingStatus != PlatformSubscriptionCanceled {
		t.Fatalf("paid access must survive cancellation: %+v", subscriptions.Subscriptions)
	}
	var sources struct{ Providers []operatorReportSource }
	roomTestRequest(t, ctx, second, http.MethodGet, "/v1/admin/platform-reconciliation", admin.AccessToken, "", http.StatusOK, &sources)
	ownSource := func() operatorReportSource {
		t.Helper()
		for _, source := range sources.Providers {
			if source.Provider == provider {
				return source
			}
		}
		t.Fatalf("missing current provider in %+v", sources)
		return operatorReportSource{}
	}
	if source := ownSource(); source.Issues != 0 || source.Pending != 0 || !source.CursorAt.Equal(canceledAt) {
		t.Fatalf("reconciliation did not converge: %+v", sources)
	}
	issues.Issues = nil
	roomTestRequest(t, ctx, first, http.MethodGet, issuesPath+"?status=resolved&provider="+provider, admin.AccessToken, "", http.StatusOK, &issues)
	if len(issues.Issues) != 1 || issues.Issues[0].ID != issueID || issues.Issues[0].Outcome != "superseded" {
		t.Fatalf("correction lost issue history: %+v", issues.Issues)
	}
	report.err = errPlatformUnavailable
	makeDue()
	if err := peer.reports.Pull(ctx, reportSource(config)); err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, second, http.MethodGet, "/v1/admin/platform-reconciliation", admin.AccessToken, "", http.StatusOK, &sources)
	if source := ownSource(); source.LastError != "provider_unavailable" || !source.CursorAt.Equal(canceledAt) ||
		len(report.requestTimes) != 3 || !report.requestTimes[1].Equal(now) || !report.requestTimes[2].Equal(canceledAt) {
		t.Fatalf("a failed report moved the checkpoint: %+v %v", sources, report.requestTimes)
	}
}
