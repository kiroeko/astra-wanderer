package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	economyapp "github.com/kiroeko/astra-wanderer/server/platform/application/economy"
)

func TestPostgresSteamOrderReconciliationAcrossHosts(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 25*time.Second)
	defer stop()
	store, peer := testPostgresStore(t), testPostgresStore(t)
	first, second := operatorTestHost(t, store, nil), operatorTestHost(t, peer, nil)
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	reader := roomTestSession(t, ctx, store, Operator, "operator")
	player := roomTestSession(t, ctx, store, Player, "game")
	create := func(name string) Character {
		t.Helper()
		character, err := store.CreateCharacter(ctx, player.ID, name, "test", []byte(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		return character
	}
	firstChar, spentChar, retiredChar := create("First refund"), create("Spent refund"), create("Retired buyer refund")
	const external = "76561197972751825"
	const order = "18446744073709551615"
	const spentOrder = "18446744073709551614"
	const retiredOrder = "18446744073709551613"
	var states sync.Map
	states.Store(order, "Succeeded")
	states.Store(spentOrder, "Succeeded")
	states.Store(retiredOrder, "Succeeded")
	merchant := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		id := query.Get("orderid")
		if r.URL.Path != "/ISteamMicroTxn/QueryTxn/v3/" || r.Method != http.MethodGet ||
			query.Get("appid") != "481" || query.Get("key") != "fixture-key" {
			http.Error(w, "wrong merchant request", http.StatusBadRequest)
			return
		}
		raw, ok := states.Load(id)
		if !ok || raw == "unavailable" {
			http.Error(w, "merchant unavailable", http.StatusServiceUnavailable)
			return
		}
		state := raw.(string)
		itemState := state
		owner := external
		if state == "mismatched-owner" {
			owner, state = "76561197972751826", "Refunded"
			itemState = state
		}
		if state == "partial-refunded" {
			state, itemState = "PartialRefund", "Refunded"
		}
		fmt.Fprintf(w, `{"response":{"result":"OK","params":{"orderid":%q,"steamid":%q,"status":%q,
			"currency":"USD","items":[{"itemid":6,"qty":1,"amount":90,"vat":9,"itemstatus":%q}]}}}`,
			id, owner, state, itemState)
	}))
	defer merchant.Close()
	steam, err := NewSteamVerifier("481", "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	steam.base = merchant.URL
	config := PlatformConfig{Key: "steam", IdentityVerifier: steam, PurchaseVerifier: steam, OrderVerifier: steam,
		Products: map[string]PlatformProduct{"6": {Currency: "USD", Amount: 99, Gold: 15, Item: ItemStack{Key: "ore", Quantity: 2}}}}
	for _, host := range []*httptest.Server{first, second} {
		if err := host.Config.Handler.(*API).registerPlatforms([]PlatformConfig{config}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.linkPlatform(ctx, player.ID, "steam", external); err != nil {
		t.Fatal(err)
	}
	const checkout = "/v1/platforms/steam/purchases"
	const orderPath = "/v1/admin/platform-purchases/steam/"
	claim := func(host *httptest.Server, id string, character Character, want int) {
		t.Helper()
		roomTestRequest(t, ctx, host, "POST", checkout, player.AccessToken,
			fmt.Sprintf(`{"order_id":%q,"character_id":%q}`, id, character.ID), want, nil)
	}
	claim(first, order, firstChar, http.StatusOK)
	claim(second, spentOrder, spentChar, http.StatusOK)
	claim(first, retiredOrder, retiredChar, http.StatusOK)
	submit := func(host *httptest.Server, token, id, key string, status int) platformReconciliation {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, "POST", host.URL+orderPath+id+"/reconcile",
			strings.NewReader(`{"reason":"Verify channel settlement"}`))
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
			t.Fatalf("reconcile %s returned %d, want %d", id, response.StatusCode, status)
		}
		var receipt platformReconciliation
		if status == http.StatusOK {
			if err := json.NewDecoder(response.Body).Decode(&receipt); err != nil {
				t.Fatal(err)
			}
		}
		return receipt
	}
	assertInventory := func(character Character, gold, ore int64) {
		t.Helper()
		got, err := peer.Inventory(ctx, player.ID, character.ID)
		var quantity int64
		if len(got.Items) == 1 && got.Items[0].Key == "ore" {
			quantity = got.Items[0].Quantity
		}
		if err != nil || got.Currencies[GoldCurrency] != gold || quantity != ore {
			t.Fatalf("inventory changed unexpectedly: %+v %v, want gold=%d ore=%d", got, err, gold, ore)
		}
	}

	submit(first, reader.AccessToken, order, rand.Text(), http.StatusForbidden)
	paidKey := rand.Text()
	if paid := submit(first, admin.AccessToken, order, paidKey, http.StatusOK); paid.Outcome != "paid" || paid.Reversal != nil {
		t.Fatalf("paid order was reversed: %+v", paid)
	}
	if err := store.unlinkPlatform(ctx, player.ID, "steam"); err != nil {
		t.Fatal(err)
	}
	if err := peer.linkPlatform(ctx, player.ID, "steam", "76561197972751826"); err != nil {
		t.Fatal(err)
	}
	states.Store(order, "mismatched-owner")
	submit(second, admin.AccessToken, order, rand.Text(), http.StatusConflict)
	assertInventory(firstChar, 15, 2)
	states.Store(order, "Refunded")
	badAuditKey := rand.Text()
	constraint := "refund_audit_failure_" + strings.ToLower(rand.Text())
	denyAudit := fmt.Sprintf(`ALTER TABLE audit_log ADD CONSTRAINT %s CHECK (details->>'request_key' IS DISTINCT FROM '%s')`,
		constraint, badAuditKey)
	if _, err := store.db.ExecContext(ctx, denyAudit); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := store.db.ExecContext(context.Background(), "ALTER TABLE audit_log DROP CONSTRAINT "+constraint); err != nil {
			t.Errorf("remove refund fixture: %v", err)
		}
	})
	submit(first, admin.AccessToken, order, badAuditKey, http.StatusInternalServerError)
	assertInventory(firstChar, 15, 2)
	if state, err := readPlatformPurchaseReversal(ctx, store.db, "steam", order); err != nil || state != nil {
		t.Fatalf("failed audit left a reversal: %+v %v", state, err)
	}

	recoveredKey := rand.Text()
	recovered := submit(first, admin.AccessToken, order, recoveredKey, http.StatusOK)
	if recovered.Reversal == nil || recovered.Reversal.Status != reversalRecovered ||
		recovered.Reversal.Kind != PlatformOrderRefunded || recovered.Reversal.RecoveredAt == nil {
		t.Fatalf("refunded order did not create a durable recovery: %+v", recovered)
	}
	assertInventory(firstChar, 0, 0)
	states.Store(order, "unavailable")
	got := submit(second, admin.AccessToken, order, recoveredKey, http.StatusOK)
	firstJSON, _ := json.Marshal(recovered)
	replayJSON, _ := json.Marshal(got)
	if string(firstJSON) != string(replayJSON) {
		t.Fatalf("cross-host replay changed its receipt: %s %s", firstJSON, replayJSON)
	}
	if paid := submit(second, admin.AccessToken, order, paidKey, http.StatusOK); paid.Outcome != "paid" {
		t.Fatalf("idempotency did not preserve the earlier check receipt: %+v", paid)
	}
	states.Store(order, "Succeeded")
	if err := peer.unlinkPlatform(ctx, player.ID, "steam"); err != nil {
		t.Fatal(err)
	}
	if err := store.linkPlatform(ctx, player.ID, "steam", external); err != nil {
		t.Fatal(err)
	}
	claim(second, order, firstChar, http.StatusConflict)
	var details operatorPurchase
	roomTestRequest(t, ctx, second, "GET", orderPath+order, admin.AccessToken, "", http.StatusOK, &details)
	if details.Reversal == nil || details.Reversal.Status != reversalRecovered || details.LedgerID == "" {
		t.Fatalf("order detail lost its original receipt or reversal: %+v", details)
	}
	if _, err := InTx(ctx, store, func(tx *sql.Tx) ([]WalletChange, error) {
		if err := economyapp.LockCharacters(ctx, tx, []string{spentChar.ID}); err != nil {
			return nil, err
		}
		return applyWalletAndRecord(ctx, tx, spentChar.ID, "fixture", "spend", goldWalletDelta(-14))
	}); err != nil {
		t.Fatal(err)
	}
	states.Store(spentOrder, "Chargedback")
	pending := submit(first, admin.AccessToken, spentOrder, rand.Text(), http.StatusOK)
	if pending.Reversal == nil || pending.Reversal.Status != reversalInsufficient || pending.Reversal.Kind != PlatformOrderChargedBack {
		t.Fatalf("spent order lacks a pending chargeback: %+v", pending)
	}
	assertInventory(spentChar, 1, 2)
	if _, err := InTx(ctx, peer, func(tx *sql.Tx) ([]WalletChange, error) {
		if err := economyapp.LockCharacters(ctx, tx, []string{spentChar.ID}); err != nil {
			return nil, err
		}
		return applyWalletAndRecord(ctx, tx, spentChar.ID, "fixture", "credit", goldWalletDelta(14))
	}); err != nil {
		t.Fatal(err)
	}
	states.Store(spentOrder, "unavailable")
	final := submit(second, admin.AccessToken, spentOrder, rand.Text(), http.StatusOK)
	if final.Reversal == nil || final.Reversal.Status != reversalRecovered ||
		!final.Reversal.ConfirmedAt.Equal(pending.Reversal.ConfirmedAt) {
		t.Fatalf("asset retry lost verified merchant evidence: %+v", final)
	}
	assertInventory(spentChar, 0, 0)
	states.Store(retiredOrder, "partial-refunded")
	if _, err := store.db.ExecContext(ctx, `UPDATE accounts SET deletion_requested_at = statement_timestamp()
		WHERE id = $1`, player.ID); err != nil {
		t.Fatal(err)
	}
	retired := submit(first, admin.AccessToken, retiredOrder, rand.Text(), http.StatusOK)
	if retired.Reversal == nil || retired.Reversal.Status != reversalOwnerUnavailable ||
		retired.Reversal.Kind != PlatformOrderRefunded || retired.Reversal.RecoveredAt != nil {
		t.Fatalf("retired purchaser did not retain verified settlement: %+v", retired)
	}
	var rows int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM asset_ledger WHERE source = 'purchase_refund'
		AND character_id IN ($1, $2, $3)`, firstChar.ID, spentChar.ID, retiredChar.ID).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("reconciliation did not write exactly one inverse entry per order: %d %v", rows, err)
	}
}
