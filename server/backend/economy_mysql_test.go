package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestMySQLSettlementAndTradeAreAtomic(t *testing.T) {
	store := testStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	create := func(name string) Character {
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
	a, b := create("甲"), create("乙")
	mode := "arena-" + rand.Text()
	now := time.Now().UTC()
	season, err := store.CreateSeason(ctx, mode, "开荒赛季", now.Add(-10*time.Second), now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateSeason(ctx, mode, "重叠赛季", now, now.Add(2*time.Hour)); !errors.Is(err, ErrConflict) {
		t.Fatalf("overlapping season was created: %v", err)
	}
	result := Victory{Room: rand.Text(), Mode: mode, Epoch: 1, Tick: 80, Characters: []string{b.ID, a.ID},
		Gold: 25, Item: ItemStack{Key: "arena-medal", Quantity: 1}, OccurredAt: time.Now().UTC()}
	awards := make(chan error, 2)
	for range 2 {
		go func() { awards <- store.AwardVictory(ctx, result) }()
	}
	for range 2 {
		if err := <-awards; err != nil {
			t.Fatal(err)
		}
	}
	altered := result
	altered.Gold = 26
	if err := store.AwardVictory(ctx, altered); !errors.Is(err, ErrConflict) {
		t.Fatalf("existing outcome ID accepted different rewards: %v", err)
	}
	if _, err := store.Inventory(ctx, b.AccountID, a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("inventory is not private: %v", err)
	}
	price := int64(7)
	request := rand.Text()
	offer, err := store.OfferTrade(ctx, a.AccountID, a.ID, b.ID, request, result.Item, price)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := store.OfferTrade(ctx, a.AccountID, a.ID, b.ID, request, result.Item, price)
	if err != nil || retry.ID != offer.ID {
		t.Fatalf("retry changed trade offer: %v", err)
	}
	if _, err := store.AcceptTrade(ctx, a.AccountID, offer.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("seller could complete the buyer's side: %v", err)
	}
	accepted := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := store.AcceptTrade(ctx, b.AccountID, offer.ID)
			accepted <- err
		}()
	}
	for range 2 {
		if err := <-accepted; err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := OpenStore(ctx, os.Getenv("ASTRA_TEST_MYSQL_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if err := restarted.CheckSchema(ctx); err != nil {
		t.Fatal(err)
	}
	aBag, err := restarted.Inventory(ctx, a.AccountID, a.ID)
	if err != nil || aBag.Gold != 32 || len(aBag.Items) != 0 {
		t.Fatalf("seller balance after restart: %+v (%v)", aBag, err)
	}
	bBag, err := restarted.Inventory(ctx, b.AccountID, b.ID)
	if err != nil || bBag.Gold != 18 || len(bBag.Items) != 1 || bBag.Items[0].Quantity != 2 {
		t.Fatalf("buyer balance after restart: %+v (%v)", bBag, err)
	}
	items, err := restarted.BattleRewards(ctx, a.AccountID, a.ID)
	if err != nil || len(items) != 1 || items[0].Gold != 25 {
		t.Fatalf("duplicate or missing durable reward: %+v, %v", items, err)
	}
	page, err := restarted.Leaderboard(ctx, mode, season.ID, "", 1)
	if err != nil || len(page.Entries) != 1 || page.Next == "" || page.Entries[0].Wins != 1 || page.Entries[0].Rank != 1 {
		t.Fatalf("first season page: %+v (%v)", page, err)
	}
	next, err := restarted.Leaderboard(ctx, mode, season.ID, page.Next, 1)
	if err != nil || len(next.Entries) != 1 || next.Entries[0].Rank != 2 || next.Entries[0].Wins != 1 || next.Next != "" {
		t.Fatalf("second season page: %+v (%v)", next, err)
	}
	if _, err := restarted.Leaderboard(ctx, mode, "", page.Next, 1); !errors.Is(err, ErrInvalid) {
		t.Fatalf("season cursor was transferable to all-time ranking: %v", err)
	}
}
