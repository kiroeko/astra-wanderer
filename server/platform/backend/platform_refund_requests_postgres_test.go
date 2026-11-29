package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/application/commerce"
)

type refundOrderFixture struct {
	proof     VerifiedPurchase
	override  atomic.Pointer[VerifiedPurchase]
	state     atomic.Pointer[PlatformOrderState]
	request   func(context.Context, string) error
	queryHits atomic.Int32
}

func (f *refundOrderFixture) VerifyOrder(_ context.Context, order string) (VerifiedPlatformOrder, error) {
	f.queryHits.Add(1)
	if order != f.proof.Order {
		return VerifiedPlatformOrder{}, ErrForbidden
	}
	proof := f.proof
	if override := f.override.Load(); override != nil {
		proof = *override
	}
	return VerifiedPlatformOrder{Purchase: proof, State: *f.state.Load()}, nil
}

func (f *refundOrderFixture) VerifyPurchase(ctx context.Context, order string) (VerifiedPurchase, error) {
	verified, err := f.VerifyOrder(ctx, order)
	if err == nil && verified.State != PlatformOrderPaid {
		return VerifiedPurchase{}, ErrForbidden
	}
	return verified.Purchase, err
}

func (f *refundOrderFixture) RequestRefund(ctx context.Context, order string) error {
	return f.request(ctx, order)
}

func TestPostgresRefundRequestSurvivesLostChannelResponseAcrossHosts(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	store, peer := testPostgresStore(t), testPostgresStore(t)
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	operator := roomTestSession(t, ctx, store, Operator, "operator")
	player := roomTestSession(t, ctx, store, Player, "game")
	character, err := store.CreateCharacter(ctx, player.ID, "Refund request", "test", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	provider := rand.Text()[:24]
	proof := VerifiedPurchase{Order: rand.Text(), Product: "coins", Amount: 50, Currency: "USD", AccountID: player.ID}
	paid, refunded := PlatformOrderPaid, PlatformOrderRefunded
	merchant := &refundOrderFixture{proof: proof}
	merchant.state.Store(&paid)
	var submissions atomic.Int32
	mode := atomic.Bool{}
	mode.Store(true)
	begun := make(chan struct{})
	release := make(chan struct{})
	merchant.request = func(network context.Context, _ string) error {
		if submissions.Add(1) == 1 {
			close(begun)
			select {
			case <-release:
			case <-network.Done():
				return network.Err()
			}
		}
		if mode.Load() {
			return errPlatformRefundDeclined
		}
		return errPlatformUnavailable // The response is lost before the settlement read reflects it.
	}
	config := PlatformConfig{Key: provider, OrderVerifier: merchant, PurchaseVerifier: merchant, RefundRequester: merchant,
		Products: map[string]PlatformProduct{"coins": {Amount: 50, Currency: "USD", Gold: 7}}}
	front, worker := operatorTestHost(t, store, nil, config), operatorTestHost(t, peer, nil, config)
	if _, err := store.purchases.ApplyVerified(ctx, purchaseProvider(config), proof, player.ID, character.ID); err != nil {
		t.Fatal(err)
	}
	detailPath := "/v1/admin/platform-purchases/" + provider + "/" + proof.Order
	submit := func(host *httptest.Server, token, key string, status int) platformRefundRequest {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, host.URL+detailPath+"/refund",
			strings.NewReader(`{"reason":"Resolve merchant support case"}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Idempotency-Key", key)
		response, err := host.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != status {
			t.Fatalf("refund returned %d, want %d", response.StatusCode, status)
		}
		var out platformRefundRequest
		if status == http.StatusOK {
			if err := json.NewDecoder(response.Body).Decode(&out); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	detail := func(host *httptest.Server) operatorPurchase {
		t.Helper()
		var out operatorPurchase
		roomTestRequest(t, ctx, host, http.MethodGet, detailPath, admin.AccessToken, "", http.StatusOK, &out)
		return out
	}
	process := func(host *httptest.Server) error {
		return host.Config.Handler.(*API).ProcessPlatformRefundRequests(ctx, provider)
	}
	makeDue := func() {
		t.Helper()
		if _, err := store.db.ExecContext(ctx, `UPDATE platform_refund_requests SET next_attempt_at = statement_timestamp()
			WHERE provider_key = $1 AND order_id = $2`, provider, proof.Order); err != nil {
			t.Fatal(err)
		}
	}

	submit(front, operator.AccessToken, rand.Text(), http.StatusForbidden)
	key := rand.Text()
	queued := submit(front, admin.AccessToken, key, http.StatusOK)
	if replay := submit(worker, admin.AccessToken, key, http.StatusOK); replay != queued || queued.Status != platformRefundPending ||
		merchant.queryHits.Load() != 0 || submissions.Load() != 0 {
		t.Fatalf("queue did not return the same durable receipt across hosts: %+v %+v", queued, replay)
	}
	submit(worker, admin.AccessToken, rand.Text(), http.StatusConflict)
	completed := make(chan error, 1)
	go func() { completed <- process(front) }()
	select {
	case <-begun:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	concurrent := process(worker)
	close(release)
	if err := errors.Join(concurrent, <-completed); err != nil {
		t.Fatal(err)
	}
	if out := detail(worker); out.Refund == nil || out.Refund.Status != platformRefundDeclined || !out.CanRefund ||
		submissions.Load() != 1 || merchant.queryHits.Load() != 2 {
		t.Fatalf("leased request did not record the provider decline: %+v", out)
	}

	mode.Store(false)
	reviewKey := rand.Text()
	review := submit(worker, admin.AccessToken, reviewKey, http.StatusOK)
	malformed := proof
	malformed.Amount = 0
	merchant.override.Store(&malformed)
	if err := process(front); err != nil {
		t.Fatal(err)
	}
	if out := detail(worker); out.Refund == nil || out.Refund.Status != platformRefundPending || submissions.Load() != 1 {
		t.Fatalf("malformed evidence became terminal or called the merchant refund: %+v", out)
	}
	mismatched := proof
	mismatched.AccountID = rand.Text()
	merchant.override.Store(&mismatched)
	makeDue()
	if err := process(front); err != nil {
		t.Fatal(err)
	}
	if out := detail(worker); out.Refund == nil || out.Refund.Status != platformRefundEvidenceMismatch || !out.CanRefund ||
		submissions.Load() != 1 || out.Reversal != nil {
		t.Fatalf("verified purchase mismatch did not stop the refund for review: %+v", out)
	}
	if replay := submit(front, admin.AccessToken, reviewKey, http.StatusOK); replay != review {
		t.Fatalf("review retry changed the queued receipt: %+v vs %+v", replay, review)
	}
	queryHits := merchant.queryHits.Load()
	makeDue()
	if err := process(worker); err != nil || merchant.queryHits.Load() != queryHits {
		t.Fatalf("terminal evidence mismatch was automatically retried: %v", err)
	}
	merchant.override.Store(nil)
	submit(worker, admin.AccessToken, rand.Text(), http.StatusOK)
	if err := process(worker); err != nil {
		t.Fatal(err)
	}
	if out := detail(front); out.Refund == nil || out.Refund.Status != platformRefundPending || out.Reversal != nil {
		t.Fatalf("indeterminate provider response prematurely resolved refund: %+v", out)
	}
	makeDue()
	if err := process(front); err != nil {
		t.Fatal(err)
	}
	if out := detail(worker); submissions.Load() != 2 || out.Refund == nil || out.Refund.Status != platformRefundPending {
		t.Fatal("an uncertain refund was redispatched while the merchant still reported paid")
	}
	merchant.state.Store(&refunded)
	makeDue()
	if err := process(front); err != nil {
		t.Fatal(err)
	}
	if out := detail(worker); out.Refund == nil || out.Refund.Status != platformRefundConfirmed || out.CanRefund ||
		out.Reversal == nil || out.Reversal.Status != reversalRecovered || submissions.Load() != 2 {
		t.Fatalf("fresh query did not recover the already-applied refund exactly once: %+v", out)
	}
	inventory, err := store.Inventory(ctx, player.ID, character.ID)
	if err != nil || inventory.Currencies[GoldCurrency] != 0 {
		t.Fatalf("refund was confirmed without reversal of the wallet grant: %+v %v", inventory, err)
	}
	var auditCount, inverseCount int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE action = 'request_platform_refund'
		AND target = $1`, provider+"/"+proof.Order).Scan(&auditCount); err != nil || auditCount != 3 {
		t.Fatalf("expected exactly three audited distinct requests: %d %v", auditCount, err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM asset_ledger WHERE source = 'purchase_refund'
		AND receipt_id = $1`, provider+"/"+proof.Order).Scan(&inverseCount); err != nil || inverseCount != 1 {
		t.Fatalf("expected one inverse asset entry: %d %v", inverseCount, err)
	}
}

func TestPostgresUnfulfilledReversalFencesDelayedPaidProof(t *testing.T) {
	ctx := t.Context()
	store, peer := testPostgresStore(t), testPostgresStore(t)
	player := roomTestSession(t, ctx, store, Player, "game")
	character, err := store.CreateCharacter(ctx, player.ID, "Unclaimed reversal", "test", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	provider := rand.Text()[:24]
	proof := VerifiedPurchase{Order: rand.Text(), Product: "coins", Amount: 75, Currency: "USD", AccountID: player.ID}
	config := PlatformConfig{Key: provider, Products: map[string]PlatformProduct{"coins": {Amount: 75, Currency: "USD", Gold: 9}}}
	assertReport := func(source *Store, proof VerifiedPurchase, state PlatformOrderState, outcome string) {
		t.Helper()
		report, err := source.ApplyPlatformOrderReport(ctx, provider, VerifiedPlatformOrder{Purchase: proof, State: state})
		if err != nil || report.Outcome != outcome {
			t.Fatalf("order %q, report %+v %v, expected %s", proof.Order, report, err, outcome)
		}
	}
	assertReport(store, proof, PlatformOrderPaid, "unfulfilled")
	assertReport(peer, proof, PlatformOrderRefunded, "unfulfilled_reversed")
	assertReport(store, proof, PlatformOrderChargedBack, "unfulfilled_reversed")
	assertReport(peer, proof, PlatformOrderPaid, "unfulfilled_reversed")
	wrong := proof
	wrong.Amount++
	assertReport(peer, wrong, PlatformOrderPaid, "mismatch")
	if _, err := store.purchases.ApplyVerified(ctx, purchaseProvider(config), proof, player.ID, character.ID); !errors.Is(err, errPlatformOrderReversed) {
		t.Fatalf("delayed paid evidence could bypass a known reversal: %v", err)
	}
	inventory, err := peer.Inventory(ctx, player.ID, character.ID)
	if err != nil || inventory.Currencies[GoldCurrency] != 0 {
		t.Fatalf("known reversal changed the buyer wallet: %+v %v", inventory, err)
	}
}

func TestPostgresRefundRequestRecheckPreservesMerchantAcceptance(t *testing.T) {
	ctx := t.Context()
	store := testPostgresStore(t)
	player := roomTestSession(t, ctx, store, Player, "game")
	character, err := store.CreateCharacter(ctx, player.ID, "Accepted refund", "test", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	provider := rand.Text()[:24]
	proof := VerifiedPurchase{Order: rand.Text(), Product: "coins", Currency: "USD", Amount: 75, AccountID: player.ID}
	config := PlatformConfig{Key: provider, Products: map[string]PlatformProduct{"coins": {Currency: "USD", Amount: 75, Gold: 9}}}
	if _, err := store.purchases.ApplyVerified(ctx, purchaseProvider(config), proof, player.ID, character.ID); err != nil {
		t.Fatal(err)
	}

	paid := PlatformOrderPaid
	var submissions atomic.Int32
	merchant := &refundOrderFixture{proof: proof, request: func(context.Context, string) error {
		submissions.Add(1)
		return errPlatformUnavailable
	}}
	merchant.state.Store(&paid)
	settlement := commerce.SettlementProvider{Key: provider, OrderVerifier: merchant, RefundRequester: merchant}
	operator := roomTestSession(t, ctx, store, Admin, "operator")
	access, valid := tokenHash(operator.AccessToken)
	if !valid {
		t.Fatal("missing live credential")
	}
	recheck := func() {
		t.Helper()
		if _, err := store.purchases.RequestRefund(ctx, operator.Identity, access, settlement, proof.Order, rand.Text(), "Recheck order"); err != nil {
			t.Fatal(err)
		}
	}
	advance := func() {
		t.Helper()
		if _, err := store.db.ExecContext(ctx, `UPDATE platform_refund_requests SET next_attempt_at = statement_timestamp()
WHERE provider_key = $1 AND order_id = $2`, provider, proof.Order); err != nil {
			t.Fatal(err)
		}
		if err := store.purchases.ProcessRefund(ctx, settlement); err != nil {
			t.Fatal(err)
		}
	}
	recheck()
	advance()
	wrong := proof
	wrong.Amount++
	merchant.override.Store(&wrong)
	advance()
	merchant.override.Store(nil)
	recheck()
	advance()
	var submitted bool
	if err := store.db.QueryRowContext(ctx, `SELECT submitted_at IS NOT NULL FROM platform_refund_requests
WHERE provider_key = $1 AND order_id = $2`, provider, proof.Order).Scan(&submitted); err != nil {
		t.Fatal(err)
	}
	if submissions.Load() != 1 || !submitted {
		t.Fatalf("refund recheck dispatched twice or forgot the previous submission: %d, %v", submissions.Load(), submitted)
	}
}
