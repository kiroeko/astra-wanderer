package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	commerceapp "github.com/kiroeko/astra-wanderer/server/platform/application/commerce"
	commercehttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/commerce"
	"github.com/kiroeko/astra-wanderer/server/platform/schema"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/commerce"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/subscriptions"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/deletion"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

func TestPostgresStandalonePurchasesAndRefunds(t *testing.T) {
	components := []schema.Component{identity.SchemaV1(), deletion.SchemaV1(), staff.SchemaV1(), identity.ProviderSchemaV1(),
		schema.PrimitivesV1(), characters.SchemaV1(), assets.SchemaV1(), commerce.SchemaV1()}
	fixture := testPostgresSelectedStore(t, "ASTRA_COMMERCE_TEST_POSTGRES_DSN", components...)
	ctx, db := t.Context(), fixture.DB()
	player, character := roomTestPlayer(t, ctx, fixture)
	admin := roomTestSession(t, ctx, fixture, Admin, "operator")
	purchases, err := commerceapp.NewPurchases(db, GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	provider := rand.Text()[:24]
	paid, refunded := PlatformOrderPaid, PlatformOrderRefunded
	order := commerceapp.VerifiedPurchase{Order: rand.Text(), Product: "pack", Currency: "USD", Amount: 100, AccountID: player.ID}
	merchant := &refundOrderFixture{proof: order, request: func(context.Context, string) error { return errPlatformUnavailable }}
	merchant.state.Store(&paid)
	offers := commerceapp.PurchaseProvider{Key: provider, Verify: merchant, Products: map[string]commerceapp.Product{
		"pack": {Currency: "USD", Amount: 100, Gold: 10},
	}}
	settlement := commerceapp.SettlementProvider{Key: provider, OrderVerifier: merchant, RefundRequester: merchant}
	mux := http.NewServeMux()
	playerRoutes, adminRoutes := standalonePolicies(t, db, mux)
	if err := commercehttp.RegisterPurchases(playerRoutes, purchases, []commerceapp.PurchaseProvider{offers}, nil); err != nil {
		t.Fatal(err)
	}
	if err := commercehttp.RegisterOperatorPurchases(adminRoutes, purchases, []commerceapp.SettlementProvider{settlement},
		func(ctx context.Context, actor identity.Identity) error {
			return staff.Authorize(ctx, db, actor, "purchases.read")
		}); err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(mux)
	defer host.Close()
	checkout := "/v1/platforms/" + provider + "/purchases"
	input := `{"order_id":"` + order.Order + `", "character_id":"` + character.ID + `"}`
	roomTestRequest(t, ctx, host, "POST", checkout, "", input, 401, nil)
	var delivery, retry commerceapp.Receipt
	roomTestRequest(t, ctx, host, "POST", checkout, player.AccessToken, input, 200, &delivery)
	roomTestRequest(t, ctx, host, "POST", checkout, player.AccessToken, input, 200, &retry)
	bag, err := fixture.Inventory(ctx, player.ID, character.ID)
	if err != nil || delivery != retry || delivery.Order != order.Order || bag.Currencies[GoldCurrency] != 10 {
		t.Fatalf("purchase and replay: %+v, %+v, %+v, %v", delivery, retry, bag, err)
	}
	path := "/v1/admin/platform-purchases/" + provider + "/" + order.Order
	key := rand.Text()
	for range 2 {
		roomTestRequest(t, ctx, host, "POST", path+"/refund", admin.AccessToken, `{"reason":"Merchant support requested a refund"}`, 200, nil, key)
	}
	merchant.state.Store(&refunded)
	if err := purchases.ProcessRefund(ctx, settlement); err != nil {
		t.Fatal(err)
	}
	var detail commerceapp.OperatorPurchase
	roomTestRequest(t, ctx, host, "GET", path, admin.AccessToken, "", 200, &detail)
	bag, err = fixture.Inventory(ctx, player.ID, character.ID)
	if err != nil || bag.Currencies[GoldCurrency] != 0 || detail.Reversal == nil || detail.Reversal.Status != commerceapp.ReversalRecovered {
		t.Fatalf("refund did not reverse the original delivery: %+v, %+v, %v", detail, bag, err)
	}
	roomTestRequest(t, ctx, host, "GET", "/v1/subscriptions", player.AccessToken, "", 404, nil)
	roomTestRequest(t, ctx, host, "GET", "/v1/rooms", player.AccessToken, "", 404, nil)

	// Reports and subscriptions are added only after standalone purchase and
	// refund acceptance. The report worker resolves a real linked account.
	additions := []schema.Component{subscriptions.SchemaV1(), commerce.ReportsSchemaV1()}
	if err := schema.Install(ctx, db, additions...); err != nil {
		t.Fatal(err)
	}
	if err := schema.CheckSelection(ctx, db, append(components, additions...)...); err != nil {
		t.Fatal(err)
	}
	const externalAccount = "module-merchant-owner"
	if err := fixture.linkPlatform(ctx, player.ID, provider, externalAccount); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	plan := subscriptions.Plan{Currency: "USD", Amount: 50, Entitlement: "member", Period: "month", Frequency: 1}
	payment := commerceapp.SubscriptionPayment{SubscriptionID: "agreement", TransactionID: "charge", Product: "membership",
		ExternalAccountID: externalAccount, Currency: "USD", Amount: 50, PeriodStart: start, PeriodEnd: plan.End(start),
		UpdatedAt: start, State: commerceapp.OrderPaid}
	report := &fixtureSettlementReport{entries: []PlatformSettlementEntry{{
		TransactionID: payment.TransactionID, SubscriptionID: payment.SubscriptionID,
		Status: "Succeeded", UpdatedAt: start, Payment: &payment,
	}}}
	source := commerceapp.ReportSourceConfig{Key: provider, Report: commerceapp.ReportConfig{Provider: report, StartAt: start.Add(-time.Hour)},
		Subscriptions: map[string]subscriptions.Plan{"membership": plan}}
	reports, err := commerceapp.NewReports(db, purchases)
	if err != nil {
		t.Fatal(err)
	}
	if err := reports.Pull(ctx, source); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := reports.Deliver(ctx, source); err != nil {
			t.Fatal(err)
		}
	}
	member, err := subscriptions.Read(ctx, db, provider, payment.SubscriptionID)
	if err != nil || member.AccountID != player.ID || !member.Entitled {
		t.Fatalf("reconciliation did not record entitlement: %+v, %v", member, err)
	}
	accountDeletion := deletion.New(db, fixture.passwords, deletion.Effects{
		Revoke: identity.RetireProviderIdentitiesTx,
		Purge: func(ctx context.Context, tx *sql.Tx, account string) error {
			return retireTestCharacters(ctx, tx, account, assets.PurgeCharactersTx)
		},
	})
	retireTestAccount(t, ctx, fixture, accountDeletion, player.ID)
	var retained int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM platform_purchases WHERE provider_key = $1 AND order_id = $2)
		+ (SELECT count(*) FROM platform_subscription_payments WHERE provider_key = $1 AND transaction_id = $3)`,
		provider, order.Order, payment.TransactionID).Scan(&retained); err != nil || retained != 2 {
		t.Fatalf("account cleanup lost payment deduplication evidence: %d, %v", retained, err)
	}
}
