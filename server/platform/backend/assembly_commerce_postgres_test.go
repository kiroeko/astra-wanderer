package backend

import (
	"context"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/application/commerce"
	commercehttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/commerce"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

func TestPostgresStandalonePurchasesAndRefunds(t *testing.T) {
	fixture := testPostgresStore(t)
	ctx, db := t.Context(), fixture.DB()
	player, character := roomTestPlayer(t, ctx, fixture)
	admin := roomTestSession(t, ctx, fixture, Admin, "operator")
	purchases, err := commerce.NewPurchases(db, GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	provider := rand.Text()[:24]
	paid, refunded := PlatformOrderPaid, PlatformOrderRefunded
	order := commerce.VerifiedPurchase{Order: rand.Text(), Product: "pack", Currency: "USD", Amount: 100, AccountID: player.ID}
	merchant := &refundOrderFixture{proof: order, request: func(context.Context, string) error { return errPlatformUnavailable }}
	merchant.state.Store(&paid)
	offers := commerce.PurchaseProvider{Key: provider, Verify: merchant, Products: map[string]commerce.Product{
		"pack": {Currency: "USD", Amount: 100, Gold: 10},
	}}
	settlement := commerce.SettlementProvider{Key: provider, OrderVerifier: merchant, RefundRequester: merchant}
	mux := http.NewServeMux()
	playerRoutes, adminRoutes := standalonePolicies(t, db, mux)
	if err := commercehttp.RegisterPurchases(playerRoutes, purchases, []commerce.PurchaseProvider{offers}, nil); err != nil {
		t.Fatal(err)
	}
	if err := commercehttp.RegisterOperatorPurchases(adminRoutes, purchases, []commerce.SettlementProvider{settlement},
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
	var delivery, retry commerce.Receipt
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
	var detail commerce.OperatorPurchase
	roomTestRequest(t, ctx, host, "GET", path, admin.AccessToken, "", 200, &detail)
	bag, err = fixture.Inventory(ctx, player.ID, character.ID)
	if err != nil || bag.Currencies[GoldCurrency] != 0 || detail.Reversal == nil || detail.Reversal.Status != commerce.ReversalRecovered {
		t.Fatalf("refund did not reverse the original delivery: %+v, %+v, %v", detail, bag, err)
	}
	roomTestRequest(t, ctx, host, "GET", "/v1/subscriptions", player.AccessToken, "", 404, nil)
	roomTestRequest(t, ctx, host, "GET", "/v1/rooms", player.AccessToken, "", 404, nil)
}
