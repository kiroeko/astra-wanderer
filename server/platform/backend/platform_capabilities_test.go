package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
)

type identityOnlyVerifier struct{}

func (identityOnlyVerifier) VerifyIdentity(_ context.Context, ticket string) (string, error) {
	if ticket != "verified-ticket" {
		return "", ErrUnauthorized
	}
	return "provider-identity", nil
}

type purchaseOnlyVerifier struct{ owner string }

func (v purchaseOnlyVerifier) VerifyPurchase(_ context.Context, order string) (VerifiedPurchase, error) {
	purchase := VerifiedPurchase{Order: order, AccountID: v.owner, Product: "pack", Currency: "USD", Amount: 199}
	switch order {
	case "unattributed-order":
		purchase.AccountID = ""
	case "ambiguous-order":
		purchase.ExternalAccountID = "claimed-external-id"
	case "different-order":
		purchase.Order = "another-order"
	}
	return purchase, nil
}

func TestPlatformCapabilityRegistration(t *testing.T) {
	identity := PlatformConfig{Key: "identity", IdentityVerifier: identityOnlyVerifier{}}
	catalog := map[string]PlatformProduct{"pack": {Currency: "USD", Amount: 199, Gold: 9}}
	purchases := PlatformConfig{Key: "shop", PurchaseVerifier: purchaseOnlyVerifier{}, Products: catalog}
	api := &API{}
	if err := api.registerPlatforms([]PlatformConfig{identity, purchases}); err != nil {
		t.Fatal(err)
	}
	catalog["pack"] = PlatformProduct{}
	if api.platforms["shop"].Products["pack"].Gold != 9 {
		t.Fatal("provider registry retained a mutable purchase catalog")
	}
	for name, configs := range map[string][]PlatformConfig{
		"no capability":   {{Key: "empty"}},
		"missing catalog": {{Key: "shop", PurchaseVerifier: purchaseOnlyVerifier{}}},
		"missing verifier": {{Key: "shop", IdentityVerifier: identityOnlyVerifier{}, Products: map[string]PlatformProduct{
			"pack": {Currency: "USD", Amount: 199, Gold: 9},
		}}},
		"duplicate key": {identity, identity},
	} {
		t.Run(name, func(t *testing.T) {
			if err := api.registerPlatforms(configs); !errors.Is(err, ErrInvalid) || len(api.platforms) != 2 {
				t.Fatalf("invalid registration changed the active registry: %v", err)
			}
		})
	}
}

func TestPostgresPlatformCapabilitiesAreIndependent(t *testing.T) {
	ctx := t.Context()
	store, peer := testPostgresStore(t), testPostgresStore(t)
	first, second := operatorTestHost(t, store, nil), operatorTestHost(t, peer, nil)
	player := roomTestSession(t, ctx, store, Player, "game")
	other := roomTestSession(t, ctx, store, Player, "game")
	buyer, err := store.CreateCharacter(ctx, player.ID, "Store buyer", "test", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	wrongBuyer, err := store.CreateCharacter(ctx, other.ID, "Other buyer", "test", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	config := []PlatformConfig{
		{Key: "identity-only", IdentityVerifier: identityOnlyVerifier{}},
		{Key: "purchase-only", PurchaseVerifier: purchaseOnlyVerifier{owner: player.ID},
			Products: map[string]PlatformProduct{"pack": {Currency: "USD", Amount: 199, Gold: 9}}},
	}
	for _, api := range []*API{first.Config.Handler.(*API), second.Config.Handler.(*API)} {
		if err := api.registerPlatforms(config); err != nil {
			t.Fatal(err)
		}
	}

	const identityPath = "/v1/platforms/identity-only"
	const purchasePath = "/v1/platforms/purchase-only"
	const ticket = `{"ticket":"verified-ticket"}`
	order := func(id, character string) string {
		return fmt.Sprintf(`{"order_id":%q,"character_id":%q}`, id, character)
	}
	roomTestRequest(t, ctx, first, http.MethodPost, identityPath+"/sessions", "", ticket, http.StatusUnauthorized, nil)
	roomTestRequest(t, ctx, first, http.MethodPut, identityPath+"/identity", player.AccessToken, ticket, http.StatusNoContent, nil)
	var signedIn Session
	roomTestRequest(t, ctx, second, http.MethodPost, identityPath+"/sessions", "", ticket, http.StatusOK, &signedIn)
	if signedIn.ID != player.ID || signedIn.Scope != "game" {
		t.Fatalf("identity-only provider returned the wrong game session: %+v", signedIn.Account)
	}
	roomTestRequest(t, ctx, first, http.MethodPost, identityPath+"/purchases", player.AccessToken,
		order("paid-order", buyer.ID), http.StatusServiceUnavailable, nil)
	roomTestRequest(t, ctx, first, http.MethodPost, purchasePath+"/sessions", "", ticket, http.StatusServiceUnavailable, nil)
	roomTestRequest(t, ctx, first, http.MethodPut, purchasePath+"/identity", player.AccessToken, ticket, http.StatusServiceUnavailable, nil)
	roomTestRequest(t, ctx, first, http.MethodDelete, purchasePath+"/identity", player.AccessToken, "", http.StatusServiceUnavailable, nil)
	roomTestRequest(t, ctx, second, http.MethodDelete, identityPath+"/identity", player.AccessToken, "", http.StatusNoContent, nil)
	if _, err := store.Authenticate(ctx, signedIn.AccessToken); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("identity-only unlink did not revoke its session: %v", err)
	}

	path := purchasePath + "/purchases"
	request := order("paid-order", buyer.ID)
	roomTestRequest(t, ctx, first, http.MethodPost, path, "", request, http.StatusUnauthorized, nil)
	roomTestRequest(t, ctx, first, http.MethodPost, path, other.AccessToken, order("paid-order", wrongBuyer.ID), http.StatusForbidden, nil)
	roomTestRequest(t, ctx, first, http.MethodPost, path, player.AccessToken,
		fmt.Sprintf(`{"order_id":"paid-order","character_id":%q,"account_id":%q}`, buyer.ID, player.ID), http.StatusBadRequest, nil)
	for _, rejected := range []string{"unattributed-order", "ambiguous-order", "different-order"} {
		roomTestRequest(t, ctx, first, http.MethodPost, path, player.AccessToken, order(rejected, buyer.ID), http.StatusForbidden, nil)
	}
	var original, replay PlatformReceipt
	roomTestRequest(t, ctx, first, http.MethodPost, path, player.AccessToken, request, http.StatusOK, &original)
	roomTestRequest(t, ctx, second, http.MethodPost, path, player.AccessToken, request, http.StatusOK, &replay)
	if original.Provider != "purchase-only" || original.Gold != 9 || original != replay {
		t.Fatalf("purchase-only verifier did not fulfill with one receipt: %+v, %+v", original, replay)
	}
	inventory, err := peer.Inventory(ctx, player.ID, buyer.ID)
	if err != nil || inventory.Currencies[GoldCurrency] != 9 {
		t.Fatalf("purchase-only fulfillment wrote an unexpected balance: %+v %v", inventory, err)
	}
}
