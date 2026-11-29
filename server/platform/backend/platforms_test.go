package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSteamVerifierRejectsIncompleteOrRefundedOrders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("appid") != "481" || q.Get("key") != "test-key" {
			http.Error(w, "missing app information", http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/ISteamUserAuth/AuthenticateUserTicket/v1/":
			if q.Get("identity") != SteamTicketIdentity || q.Get("ticket") != "deadbeef" {
				http.Error(w, "invalid ticket inputs", http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, `{"response":{"params":{"result":"OK","steamid":"76561197972751825"}}}`)
		case "/ISteamMicroTxn/QueryTxn/v3/":
			status := "Succeeded"
			if q.Get("orderid") == "32" {
				status = "Refunded"
			}
			fmt.Fprintf(w, `{"response":{"result":"OK","params":{"orderid":"%s","steamid":"76561197972751825",
				"status":"%s","currency":"USD","items":[{"itemid":6,"qty":1,"amount":90,"vat":9,"itemstatus":"Succeeded"}]}}}`,
				q.Get("orderid"), status)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	steam, err := NewSteamVerifier("481", "test-key")
	if err != nil {
		t.Fatal(err)
	}
	steam.base = server.URL
	subject, err := steam.VerifyIdentity(t.Context(), "deadbeef")
	if err != nil || subject != "76561197972751825" {
		t.Fatalf("unexpected verified SteamID: %q %v", subject, err)
	}
	order, err := steam.VerifyPurchase(t.Context(), "31")
	if err != nil || order != (VerifiedPurchase{Order: "31", ExternalAccountID: subject, Product: "6", Currency: "USD", Amount: 99}) {
		t.Fatalf("wrong completed order: %+v %v", order, err)
	}
	if _, err := steam.VerifyPurchase(t.Context(), "32"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("accepted refunded order: %v", err)
	}
	if _, err := steam.VerifyIdentity(t.Context(), "not-hex"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("accepted malformed ticket: %v", err)
	}
}

func (s *Store) linkPlatform(ctx context.Context, account, provider, external string) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := lockAccounts(ctx, tx, account); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, linkPlatformInTx(ctx, tx, account, provider, external)
	})
	return err
}

func (s *Store) unlinkPlatform(ctx context.Context, account, provider string) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (int64, error) {
		if err := lockAccounts(ctx, tx, account); err != nil {
			return 0, err
		}
		return unlinkPlatformInTx(ctx, tx, account, provider, "")
	})
	return err
}

func TestPostgresPlatformIdentityAndExactlyOnceRedemption(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	makeCharacter := func(name string) Character {
		t.Helper()
		account, err := store.CreateAccount(ctx, strings.ToLower(rand.Text())+"@example.test", name, rand.Text(), Player)
		if err != nil {
			t.Fatal(err)
		}
		character, err := store.CreateCharacter(ctx, account.ID, name, "vanguard", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		return character
	}
	a, b := makeCharacter("平台玩家甲"), makeCharacter("平台玩家乙")
	platform := "test-platform"
	external, orderID := rand.Text(), rand.Text()
	if _, err := store.platformLogin(ctx, platform, external); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("an unlinked identity logged in: %v", err)
	}
	if err := store.linkPlatform(ctx, a.AccountID, platform, external); err != nil {
		t.Fatal(err)
	}
	if err := store.linkPlatform(ctx, b.AccountID, platform, external); !errors.Is(err, ErrConflict) {
		t.Fatalf("a second account obtained the linked identity: %v", err)
	}
	session, err := store.platformLogin(ctx, platform, external)
	if err != nil || session.Account.ID != a.AccountID || session.Scope != "game" {
		t.Fatalf("could not sign into the linked game account: %v", err)
	}
	config := PlatformConfig{Key: platform, Products: map[string]PlatformProduct{
		"17": {Amount: 199, Currency: "USD", Gold: 10, Item: ItemStack{Key: "test-purchase", Quantity: 2}},
	}}
	receipt := VerifiedPurchase{Order: orderID, ExternalAccountID: external, Product: "17", Currency: "USD", Amount: 199}
	if _, err := store.purchases.ApplyVerified(ctx, purchaseProvider(config), receipt, b.AccountID, b.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a different account redeemed the purchase: %v", err)
	}
	underpaid := receipt
	underpaid.Amount--
	if _, err := store.purchases.ApplyVerified(ctx, purchaseProvider(config), underpaid, a.AccountID, a.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("accepted underpayment: %v", err)
	}
	type outcome struct {
		receipt PlatformReceipt
		err     error
	}
	runs := make(chan outcome, 2)
	for _, host := range []*Store{store, peer} {
		go func() {
			award, err := host.purchases.ApplyVerified(ctx, purchaseProvider(config), receipt, a.AccountID, a.ID)
			runs <- outcome{award, err}
		}()
	}
	first, second := <-runs, <-runs
	if first.err != nil || second.err != nil || first.receipt != second.receipt {
		t.Fatalf("share of purchase receipts was inconsistent: %v %v", first, second)
	}
	inventory, err := store.Inventory(ctx, a.AccountID, a.ID)
	if err != nil || inventory.Currencies[GoldCurrency] != 10 || len(inventory.Items) != 1 || inventory.Items[0] != config.Products["17"].Item {
		t.Fatalf("purchase delivered an unexpected balance: %v %v", inventory, err)
	}
	if err := store.unlinkPlatform(ctx, a.AccountID, platform); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Authenticate(ctx, session.AccessToken); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("unlink left the platform session active: %v", err)
	}
}
