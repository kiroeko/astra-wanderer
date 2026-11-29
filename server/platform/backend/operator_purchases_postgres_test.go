package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type purchaseOperatorVerifier struct {
	external string
	amount   int64
	calls    atomic.Uint32
}

func (v *purchaseOperatorVerifier) VerifyIdentity(context.Context, string) (string, error) {
	return v.external, nil
}

func (v *purchaseOperatorVerifier) VerifyPurchase(_ context.Context, order string) (VerifiedPurchase, error) {
	v.calls.Add(1)
	if order == "provider-declined" {
		return VerifiedPurchase{}, ErrForbidden
	}
	return VerifiedPurchase{Order: order, ExternalAccountID: v.external, Product: "fixture-product", Currency: "USD", Amount: v.amount}, nil
}

func TestPostgresOperatorPurchaseReceiptsAcrossHosts(t *testing.T) {
	ctx := t.Context()
	store, peer := testPostgresStore(t), testPostgresStore(t)
	first, second := operatorTestHost(t, store, nil), operatorTestHost(t, peer, nil)
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	allowed := roomTestSession(t, ctx, store, Operator, "operator")
	denied := roomTestSession(t, ctx, store, Operator, "operator")
	player := roomTestSession(t, ctx, store, Player, "game")
	other := roomTestSession(t, ctx, store, Player, "game")
	for _, grant := range []struct {
		subject    Session
		permission string
	}{
		{allowed, "purchases.read"}, {denied, "characters.read"},
	} {
		key := "purchase-" + strings.ToLower(rand.Text())
		roomTestRequest(t, ctx, first, http.MethodPost, "/v1/admin/acl/templates", admin.AccessToken,
			fmt.Sprintf(`{"key":%q,"name":"Purchase receipt fixture","permissions":[%q]}`, key, grant.permission), http.StatusCreated, nil)
		roomTestRequest(t, ctx, second, http.MethodPatch, "/v1/admin/accounts/"+grant.subject.ID+"/access", admin.AccessToken,
			fmt.Sprintf(`{"previous":"","template":%q}`, key), http.StatusNoContent, nil)
	}
	character, err := store.CreateCharacter(ctx, player.ID, "Purchase fixture", "test", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	otherCharacter, err := store.CreateCharacter(ctx, other.ID, "Other buyer", "test", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	suffix := strings.ToLower(rand.Text()[:8])
	primary, secondary := "store-a-"+suffix, "store-z-"+suffix
	const amount = 9007199254740993
	const order = "18446744073709551615"
	verifier := &purchaseOperatorVerifier{external: rand.Text(), amount: amount}
	product := PlatformProduct{Currency: "USD", Amount: amount, Gold: 7, Item: ItemStack{Key: "ore", Quantity: 2}}
	config := PlatformConfig{Key: primary, IdentityVerifier: verifier, PurchaseVerifier: verifier,
		Products: map[string]PlatformProduct{"fixture-product": product}}
	otherConfig := config
	otherConfig.Key = secondary
	if err := first.Config.Handler.(*API).registerPlatforms([]PlatformConfig{config, otherConfig}); err != nil {
		t.Fatal(err)
	}
	// The second host has disabled one of the channels whose receipts it reads.
	if err := second.Config.Handler.(*API).registerPlatforms([]PlatformConfig{config}); err != nil {
		t.Fatal(err)
	}
	if err := store.linkPlatform(ctx, player.ID, primary, verifier.external); err != nil {
		t.Fatal(err)
	}
	if err := store.linkPlatform(ctx, player.ID, secondary, verifier.external); err != nil {
		t.Fatal(err)
	}
	const purchases = "/v1/admin/platform-purchases"
	primaryPath := purchases + "/" + primary + "/" + order
	secondaryPath := purchases + "/" + secondary + "/" + order
	for _, path := range []string{purchases, primaryPath} {
		roomTestRequest(t, ctx, first, http.MethodGet, path, denied.AccessToken, "", http.StatusForbidden, nil)
		roomTestRequest(t, ctx, second, http.MethodGet, path, player.AccessToken, "", http.StatusForbidden, nil)
		roomTestRequest(t, ctx, second, http.MethodGet, path, "", "", http.StatusUnauthorized, nil)
	}
	roomTestRequest(t, ctx, second, http.MethodGet, "/v1/admin/characters/"+character.ID, allowed.AccessToken, "", http.StatusForbidden, nil)

	orderRequest := fmt.Sprintf(`{"order_id":%q,"character_id":%q}`, order, character.ID)
	playerPath := "/v1/platforms/" + primary + "/purchases"
	var original, replay PlatformReceipt
	roomTestRequest(t, ctx, first, http.MethodPost, playerPath, player.AccessToken, orderRequest, http.StatusOK, &original)
	var committed operatorPurchase
	roomTestRequest(t, ctx, second, http.MethodGet, primaryPath, allowed.AccessToken, "", http.StatusOK, &committed)
	if committed.Account != player.ID || committed.Character != character.ID || committed.Amount != strconv.FormatInt(amount, 10) ||
		committed.Currency != "USD" || committed.Gold != 7 || committed.Item != product.Item || committed.LedgerID == "" ||
		committed.RecordedAt.IsZero() {
		t.Fatalf("receipt details lost stored fulfillment data: %+v", committed)
	}
	roomTestRequest(t, ctx, second, http.MethodPost, playerPath, player.AccessToken, orderRequest, http.StatusOK, &replay)
	var afterReplay operatorPurchase
	roomTestRequest(t, ctx, first, http.MethodGet, primaryPath, allowed.AccessToken, "", http.StatusOK, &afterReplay)
	if original != replay || afterReplay != committed {
		t.Fatalf("replay changed order or timestamp: %+v, %+v", committed, afterReplay)
	}
	roomTestRequest(t, ctx, first, http.MethodPost, "/v1/platforms/"+secondary+"/purchases", player.AccessToken, orderRequest, http.StatusOK, nil)
	var disabled operatorPurchase
	roomTestRequest(t, ctx, second, http.MethodGet, secondaryPath, allowed.AccessToken, "", http.StatusOK, &disabled)
	if disabled.Provider != secondary || disabled.Order != order || disabled.LedgerID == "" || disabled.LedgerID == committed.LedgerID {
		t.Fatalf("same order ID under another disabled provider was merged: %+v", disabled)
	}
	var wire map[string]json.RawMessage
	roomTestRequest(t, ctx, second, http.MethodGet, primaryPath, allowed.AccessToken, "", http.StatusOK, &wire)
	fields := []string{"provider", "order_id", "account_id", "character_id", "product", "amount", "currency", "gold", "item", "recorded_at", "ledger_id"}
	if len(wire) != len(fields) || string(wire["amount"]) != `"9007199254740993"` || string(wire["order_id"]) != `"18446744073709551615"` {
		t.Fatalf("unsafe receipt wire fields: %v", wire)
	}
	for _, key := range fields {
		if _, found := wire[key]; !found {
			t.Fatalf("receipt is missing %s: %v", key, wire)
		}
	}
	roomTestRequest(t, ctx, first, http.MethodPost, playerPath, player.AccessToken,
		fmt.Sprintf(`{"order_id":"provider-declined","character_id":%q}`, character.ID), http.StatusForbidden, nil)
	roomTestRequest(t, ctx, second, http.MethodGet, purchases+"/"+primary+"/provider-declined", allowed.AccessToken, "", http.StatusNotFound, nil)
	roomTestRequest(t, ctx, second, http.MethodGet, purchases+"/absent/"+order, allowed.AccessToken, "", http.StatusNotFound, nil)
	inventory, err := store.Inventory(ctx, player.ID, character.ID)
	if err != nil || inventory.Currencies[GoldCurrency] != 14 || len(inventory.Items) != 1 || inventory.Items[0].Quantity != 4 {
		t.Fatalf("replay/decline or operator reads changed fulfillment: %+v %v", inventory, err)
	}
	verifyCalls := verifier.calls.Load()

	tiedAt := time.Date(2026, time.January, 3, 12, 1, 2, 234567000, time.UTC)
	execAccountPurgeFixture(t, store, `UPDATE platform_purchases SET recorded_at = $1 WHERE account_id = $2`, tiedAt, player.ID)
	// Both companions hit the exclusive upper date or a different ownership
	// scope even though their order IDs are otherwise exact matches.
	execAccountPurgeFixture(t, store, `INSERT INTO platform_purchases
		(provider_key, order_id, account_id, character_id, product_key, gold, item_key, quantity, amount, currency, recorded_at)
		VALUES ($1, $3, $4, $5, 'other', 1, '', 0, 10, 'USD', $6), ($2, $3, $7, $8, 'other', 1, '', 0, 10, 'USD', $9)`,
		"cutoff-"+suffix, "other-"+suffix, order, player.ID, character.ID, tiedAt.Add(time.Microsecond), other.ID, otherCharacter.ID, tiedAt)
	filter := url.Values{"account_id": {player.ID}, "order_id": {order}, "limit": {"1"},
		"from": {tiedAt.Format(time.RFC3339Nano)}, "until": {tiedAt.Add(time.Microsecond).Format(time.RFC3339Nano)}}
	var recent, older operatorPurchasePage
	roomTestRequest(t, ctx, second, http.MethodGet, purchases+"?"+filter.Encode(), allowed.AccessToken, "", http.StatusOK, &recent)
	if len(recent.Purchases) != 1 || recent.Purchases[0].Provider != secondary || recent.Next == "" ||
		recent.Purchases[0].LedgerID != "" {
		t.Fatalf("wrong first order page or list includes detail-only fields: %+v", recent)
	}
	filter.Set("after", recent.Next)
	roomTestRequest(t, ctx, first, http.MethodGet, purchases+"?"+filter.Encode(), allowed.AccessToken, "", http.StatusOK, &older)
	if len(older.Purchases) != 1 || older.Purchases[0].Provider != primary || older.Next != "" {
		t.Fatalf("tied receipts skipped or repeated across hosts: %+v", older)
	}
	filter.Set("provider", primary)
	roomTestRequest(t, ctx, second, http.MethodGet, purchases+"?"+filter.Encode(), allowed.AccessToken, "", http.StatusBadRequest, nil)
	filter.Del("after")
	roomTestRequest(t, ctx, first, http.MethodGet, purchases+"?"+filter.Encode(), allowed.AccessToken, "", http.StatusOK, &older)
	if len(older.Purchases) != 1 || older.Purchases[0].Provider != primary || older.Next != "" {
		t.Fatalf("provider filter failed: %+v", older)
	}
	const sameProviderOrder = "999999"
	execAccountPurgeFixture(t, store, `INSERT INTO platform_purchases
		(provider_key, order_id, account_id, character_id, product_key, gold, item_key, quantity, amount, currency, recorded_at)
		VALUES ($1, $2, $3, $4, 'same-provider', 1, '', 0, 10, 'USD', $5)`, primary, sameProviderOrder, player.ID, character.ID, tiedAt)
	filter.Del("order_id")
	roomTestRequest(t, ctx, second, http.MethodGet, purchases+"?"+filter.Encode(), allowed.AccessToken, "", http.StatusOK, &recent)
	if len(recent.Purchases) != 1 || recent.Purchases[0].Order != sameProviderOrder || recent.Next == "" {
		t.Fatalf("order ID did not break a tie within the provider: %+v", recent)
	}
	filter.Set("after", recent.Next)
	roomTestRequest(t, ctx, first, http.MethodGet, purchases+"?"+filter.Encode(), allowed.AccessToken, "", http.StatusOK, &older)
	if len(older.Purchases) != 1 || older.Purchases[0].Order != order || older.Next != "" {
		t.Fatalf("provider/order tiebreaker did not continue: %+v", older)
	}
	filter.Del("after")
	filter.Del("provider")
	filter.Set("order_id", order)
	filter.Set("from", tiedAt.Add(time.Nanosecond).Format(time.RFC3339Nano))
	filter.Set("until", tiedAt.Add(time.Microsecond+time.Nanosecond).Format(time.RFC3339Nano))
	roomTestRequest(t, ctx, second, http.MethodGet, purchases+"?"+filter.Encode(), allowed.AccessToken, "", http.StatusOK, &older)
	if len(older.Purchases) != 1 || older.Purchases[0].Provider != "cutoff-"+suffix || older.Next != "" {
		t.Fatalf("submicrosecond bounds did not respect receipt precision: %+v", older)
	}
	roomTestRequest(t, ctx, second, http.MethodGet, purchases+"?until=0001-01-01T00:00:00Z", allowed.AccessToken, "", http.StatusOK, &older)
	if len(older.Purchases) != 0 || older.Next != "" {
		t.Fatalf("explicit earliest cutoff returned unfiltered results: %+v", older)
	}
	for _, invalid := range []string{"?after=broken", "?limit=101", "?provider=a&provider=b", "?from=not-a-date",
		"?from=2026-02-01T00:00:00Z&until=2026-01-01T00:00:00Z", "?order_id=%00"} {
		roomTestRequest(t, ctx, first, http.MethodGet, purchases+invalid, allowed.AccessToken, "", http.StatusBadRequest, nil)
	}

	roomTestRequest(t, ctx, first, http.MethodDelete, "/v1/platforms/"+primary+"/identity", player.AccessToken, "", http.StatusNoContent, nil)
	execAccountPurgeFixture(t, store, "UPDATE accounts SET deletion_requested_at = statement_timestamp() WHERE id = $1", player.ID)
	if _, err := InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, store.purgeAccountData(ctx, tx, player.ID, nil)
	}); err != nil {
		t.Fatal(err)
	}
	var retained operatorPurchase
	roomTestRequest(t, ctx, second, http.MethodGet, primaryPath, allowed.AccessToken, "", http.StatusOK, &retained)
	if retained.Account != player.ID || retained.Character != character.ID || retained.Amount != committed.Amount ||
		retained.LedgerID != "" || !retained.RecordedAt.Equal(tiedAt) {
		t.Fatalf("deletion lost durable receipt or kept deleted asset evidence: %+v", retained)
	}
	if verifier.calls.Load() != verifyCalls {
		t.Fatal("read-only operator receipt search consulted the verifier")
	}
}
