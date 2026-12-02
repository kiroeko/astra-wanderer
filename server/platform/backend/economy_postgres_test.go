package backend

import (
	"context"
	"crypto/rand"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"
	"time"

	economyapp "github.com/kiroeko/astra-wanderer/server/platform/application/economy"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/seasons"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresSettlementAndTradeAreAtomic(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	create := func(name string) Character {
		t.Helper()
		account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: name, Password: rand.Text()}, Player)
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
	season, err := seasons.Create(ctx, store.db, mode, "开荒赛季", now.Add(-10*time.Second), now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seasons.Create(ctx, store.db, mode, "重叠赛季", now, now.Add(2*time.Hour)); !errors.Is(err, seasons.ErrOverlap) {
		t.Fatalf("overlapping season was created: %v", err)
	}
	result := RoomReward{ID: rand.Text(), Source: "contest", NotificationKind: "contest_award", CountWin: true, Room: rand.Text(), Mode: mode, Epoch: uint64(1)<<63 + 31, Tick: 80, Characters: []string{b.ID, a.ID},
		Gold: 25, Item: ItemStack{Key: "arena-medal", Quantity: 1}, OccurredAt: time.Now().UTC()}
	awards := make(chan error, 2)
	for _, host := range []*Store{store, peer} {
		go func() { awards <- host.ApplyRoomReward(ctx, result) }()
	}
	for range 2 {
		if err := <-awards; err != nil {
			t.Fatal(err)
		}
	}
	altered := result
	altered.Gold = 26
	if err := store.ApplyRoomReward(ctx, altered); !errors.Is(err, ErrConflict) {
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
	for _, host := range []*Store{store, peer} {
		go func() {
			_, err := host.AcceptTrade(ctx, b.AccountID, offer.ID)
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
	restarted, err := OpenStore(ctx, os.Getenv("ASTRA_TEST_POSTGRES_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if err := restarted.CheckSchema(ctx); err != nil {
		t.Fatal(err)
	}
	aBag, err := restarted.Inventory(ctx, a.AccountID, a.ID)
	if err != nil || aBag.Currencies[GoldCurrency] != 32 || len(aBag.Items) != 0 {
		t.Fatalf("seller balance after restart: %+v (%v)", aBag, err)
	}
	bBag, err := restarted.Inventory(ctx, b.AccountID, b.ID)
	if err != nil || bBag.Currencies[GoldCurrency] != 18 || len(bBag.Items) != 1 || bBag.Items[0].Quantity != 2 {
		t.Fatalf("buyer balance after restart: %+v (%v)", bBag, err)
	}
	items, err := restarted.RewardReceipts(ctx, a.AccountID, a.ID)
	if err != nil || len(items) != 1 || items[0].Gold != 25 {
		t.Fatalf("duplicate or missing durable reward: %+v, %v", items, err)
	}
	aLedger, err := economyapp.ReadLedger(ctx, restarted.db, a.ID, 0)
	if err != nil || len(aLedger) != 2 || aLedger[0].Source != "trade" || aLedger[0].ReceiptID != offer.ID ||
		!maps.Equal(aLedger[0].CurrencyDeltas, goldWalletDelta(7)) || aLedger[0].Item.Quantity != -1 || aLedger[1].ReceiptID != items[0].ResultID {
		t.Fatalf("seller ledger differs from settlements: %+v (%v)", aLedger, err)
	}
	bLedger, err := economyapp.ReadLedger(ctx, restarted.db, b.ID, 0)
	if err != nil || len(bLedger) != 2 || !maps.Equal(bLedger[0].CurrencyDeltas, goldWalletDelta(-7)) || bLedger[0].Item.Quantity != 1 {
		t.Fatalf("buyer ledger differs from settlements: %+v (%v)", bLedger, err)
	}
	earlier, err := economyapp.ReadLedger(ctx, restarted.db, a.ID, aLedger[0].ID)
	if err != nil || len(earlier) != 1 || earlier[0].Source != "contest" {
		t.Fatalf("ledger cursor did not retrieve earlier changes: %+v (%v)", earlier, err)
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
	near, err := restarted.LeaderboardAround(ctx, mode, season.ID, next.Entries[0].Character, 2)
	if err != nil || len(near.Entries) != 2 || near.Entries[0] != page.Entries[0] || near.Entries[1] != next.Entries[0] || near.Next != "" {
		t.Fatalf("nearby ranking at the end did not fill from above: %+v (%v)", near, err)
	}
	only, err := restarted.LeaderboardAround(ctx, mode, season.ID, next.Entries[0].Character, 1)
	if err != nil || len(only.Entries) != 1 || only.Entries[0] != next.Entries[0] {
		t.Fatalf("single-entry nearby ranking did not center the requested character: %+v (%v)", only, err)
	}
	if _, err := restarted.LeaderboardAround(ctx, mode, season.ID, rand.Text(), 5); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unranked character gave a nearby ranking: %v", err)
	}
}

func TestPostgresRewardOutboxRecoversAcrossRestart(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: "结算测试", Password: rand.Text()}, Player)
	if err != nil {
		t.Fatal(err)
	}
	character, err := store.CreateCharacter(ctx, account.ID, "测试角色", "vanguard", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	result := RoomReward{ID: rand.Text(), Source: "quest", Room: rand.Text(), Mode: "quest-" + rand.Text(), Epoch: 1, Tick: 40, Characters: []string{character.ID},
		Gold: 25, Item: ItemStack{Key: "arena-medal", Quantity: 1}, OccurredAt: time.Now().UTC()}
	attempts := 0
	err = CommitIdempotent(ctx, DefaultRewardCommitTimeout, func(ctx context.Context) error {
		attempts++
		if err := store.stageRoomReward(ctx, result); err != nil {
			return err
		}
		if attempts == 1 {
			return driver.ErrBadConn // The COMMIT succeeded but the acknowledgment was lost.
		}
		return nil
	})
	if err != nil || attempts != 2 {
		t.Fatalf("ambiguous commit recovery: attempts=%d, %v", attempts, err)
	}
	conflict := result
	conflict.Gold++
	if err := store.stageRoomReward(ctx, conflict); !errors.Is(err, ErrConflict) {
		t.Fatalf("pending reward accepted a conflicting payload: %v", err)
	}
	if bag, err := store.Inventory(ctx, account.ID, character.ID); err != nil || len(bag.Currencies) != 0 {
		t.Fatalf("staging already changed assets: %+v %v", bag, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := OpenStore(ctx, os.Getenv("ASTRA_TEST_POSTGRES_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- restarted.settlePendingRewards(ctx) }()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if bag, err := restarted.Inventory(ctx, account.ID, character.ID); err != nil || bag.Currencies[GoldCurrency] != 25 ||
		len(bag.Items) != 1 || bag.Items[0] != result.Item {
		t.Fatalf("outbox recovery changed the payout: %+v %v", bag, err)
	}
	ledger, err := economyapp.ReadLedger(ctx, restarted.db, character.ID, 0)
	if err != nil || len(ledger) != 1 || ledger[0].Source != "quest" || ledger[0].ReceiptID != result.ID {
		t.Fatalf("unranked reward ledger: %+v, %v", ledger, err)
	}
	var scores, notices int
	if err := restarted.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM leaderboard_scores WHERE character_id = $1),
		(SELECT COUNT(*) FROM notifications WHERE account_id = $2 AND event_key = $3)`,
		character.ID, account.ID, "reward/"+result.ID+"/"+character.ID).Scan(&scores, &notices); err != nil || scores != 0 || notices != 0 {
		t.Fatalf("unranked, silent payout produced %d scores and %d notifications: %v", scores, notices, err)
	}
	changedPolicy := result
	changedPolicy.CountWin = true
	if err := restarted.stageRoomReward(ctx, changedPolicy); !errors.Is(err, ErrConflict) {
		t.Fatalf("settled ID admitted a different ranking policy: %v", err)
	}
	if err := restarted.stageRoomReward(ctx, result); err != nil {
		t.Fatalf("identical retry after receipt: %v", err)
	}
	if err := restarted.stageRoomReward(ctx, conflict); !errors.Is(err, ErrConflict) {
		t.Fatalf("settled result admitted a conflicting intent: %v", err)
	}
	var queued bool
	if err := restarted.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM reward_outbox WHERE result_id = $1)`, result.ID).
		Scan(&queued); err != nil || queued {
		t.Fatalf("committed payout remained queued: %t, %v", queued, err)
	}
}

func TestPostgresAssetGrantAndNotificationRollback(t *testing.T) {
	first, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	operator := roomTestSession(t, ctx, first, Admin, "operator")
	access, _ := tokenHash(operator.AccessToken)
	account, err := peer.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), DisplayName: "Reward recipient", Password: rand.Text()}, Player)
	if err != nil {
		t.Fatal(err)
	}
	character, err := peer.CreateCharacter(ctx, account.ID, "Recipient", "vanguard", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	input := assets.Grant{Currencies: WalletAmounts{GoldCurrency: 7, "grant-token": 19},
		Item: ItemStack{Key: "grant-token", Quantity: 2}, Reason: "Authorized fixture"}
	if _, err := first.assetAdmin.Grant(ctx, Identity{Account: account}, access, character.ID, "unauthorized", input); !errors.Is(err, ErrForbidden) {
		t.Fatalf("player granted their own assets: %v", err)
	}
	type outcome struct {
		receipt assets.GrantReceipt
		err     error
	}
	request := rand.Text()
	// The inbox is written after the receipt, asset changes, ledger and
	// audit. Force its insert to fail for just this grant recipient.
	constraint := "grant_inbox_failure_" + strings.ToLower(rand.Text())
	query := fmt.Sprintf(`ALTER TABLE notifications ADD CONSTRAINT %s CHECK (kind <> 'asset_grant' OR account_id <> '%s') NOT VALID`,
		constraint, account.ID)
	if _, err := first.db.ExecContext(ctx, query); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := first.db.ExecContext(cleanup, "ALTER TABLE notifications DROP CONSTRAINT IF EXISTS "+constraint); err != nil {
			t.Errorf("remove grant inbox fixture: %v", err)
		}
	})
	if _, err := first.assetAdmin.Grant(ctx, operator.Identity, access, character.ID, request, input); SQLState(err) != "23514" {
		t.Fatalf("expected the inbox insert to fail: %v", err)
	}
	if inventory, err := peer.Inventory(ctx, account.ID, character.ID); err != nil ||
		len(inventory.Currencies) != 0 || len(inventory.Items) != 0 {
		t.Fatalf("failed notification leaked inventory: %+v, %v", inventory, err)
	}
	var leftWrites bool
	if err := peer.db.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM operator_grants WHERE character_id = $1)
		OR EXISTS (SELECT 1 FROM asset_ledger WHERE character_id = $1)
		OR EXISTS (SELECT 1 FROM audit_log WHERE target = $1 AND action = 'grant_assets')
		OR EXISTS (SELECT 1 FROM live_topics WHERE topic = $2)`, character.ID, inbox.Topic(account.ID)).
		Scan(&leftWrites); err != nil || leftWrites {
		t.Fatalf("failed notification leaked a grant write: %t, %v", leftWrites, err)
	}
	if _, err := first.db.ExecContext(ctx, "ALTER TABLE notifications DROP CONSTRAINT "+constraint); err != nil {
		t.Fatal(err)
	}
	results := make(chan outcome, 2)
	for _, host := range []*Store{first, peer} {
		go func() {
			receipt, err := host.assetAdmin.Grant(ctx, operator.Identity, access, character.ID, request, input)
			results <- outcome{receipt, err}
		}()
	}
	a, b := <-results, <-results
	if a.err != nil || b.err != nil || a.receipt.ID == "" || a.receipt.ID != b.receipt.ID || !a.receipt.At.Equal(b.receipt.At) {
		t.Fatalf("retry did not return its committed grant: %+v %+v", a, b)
	}
	altered := input
	altered.Currencies = maps.Clone(input.Currencies)
	altered.Currencies["grant-token"]++
	if _, err := peer.assetAdmin.Grant(ctx, operator.Identity, access, character.ID, request, altered); !errors.Is(err, ErrConflict) {
		t.Fatalf("grant key admitted a different payout: %v", err)
	}
	if got, err := first.Inventory(ctx, account.ID, character.ID); err != nil || !maps.Equal(got.Currencies, positiveBalances(input.Currencies)) ||
		len(got.Items) != 1 || got.Items[0] != input.Item {
		t.Fatalf("grant inventory: %+v, %v", got, err)
	}
	if ledger, err := economyapp.ReadLedger(ctx, peer.db, character.ID, ^uint64(0)); err != nil || len(ledger) != 1 ||
		ledger[0].ReceiptID != a.receipt.ID || ledger[0].RequestKey != request || ledger[0].Reason != input.Reason ||
		!maps.Equal(ledger[0].CurrencyDeltas, input.Currencies) || !maps.Equal(a.receipt.Currencies, b.receipt.Currencies) {
		t.Fatalf("grant ledger: %+v, %v", ledger, err)
	}
	inboxItems, err := peer.Inbox.List(ctx, account.ID, 0, true)
	if err != nil || len(inboxItems) != 1 || inboxItems[0].Kind != "asset_grant" || inboxItems[0].ID == 0 {
		t.Fatalf("grant notification: %+v, %v", inboxItems, err)
	}
	notif := inboxItems[0].ID
	for _, host := range []*Store{first, peer} {
		if err := host.Inbox.MarkRead(ctx, account.ID, notif); err != nil {
			t.Fatal(err)
		}
	}
	inboxItems, err = peer.Inbox.List(ctx, account.ID, 0, false)
	if err != nil || len(inboxItems) != 1 || inboxItems[0].ReadAt == nil {
		t.Fatalf("notification read did not persist: %+v, %v", inboxItems, err)
	}
	for _, host := range []*Store{first, peer} {
		if err := host.Inbox.Delete(ctx, account.ID, []uint64{notif, ^uint64(0)}); err != nil {
			t.Fatal(err)
		}
	}
	var feedRevision uint64
	if err := peer.db.QueryRowContext(ctx, `SELECT revision FROM live_topics WHERE topic = $1`, inbox.Topic(account.ID)).Scan(&feedRevision); err != nil || feedRevision != 3 {
		t.Fatalf("idempotent mutations advanced inbox revision %d: %v", feedRevision, err)
	}
	if _, err := first.db.ExecContext(ctx, `UPDATE wallets SET balance = $2 WHERE character_id = $1 AND currency_key = 'gold'`,
		character.ID, maxWalletBalance); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.assetAdmin.Grant(ctx, operator.Identity, access, character.ID, "exceeds-wallet", input); !errors.Is(err, ErrConflict) {
		t.Fatalf("database accepted an over-limit grant: %v", err)
	}
	var grants, audits, notices int
	if err := first.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM operator_grants WHERE character_id = $1),
		(SELECT COUNT(*) FROM audit_log WHERE target = $1 AND action = 'grant_assets'),
		(SELECT COUNT(*) FROM notifications WHERE account_id = $2)`, character.ID, account.ID).Scan(&grants, &audits, &notices); err != nil ||
		grants != 1 || audits != 1 || notices != 1 {
		t.Fatalf("rollback leaked %d grants, %d audits, %d notifications: %v", grants, audits, notices, err)
	}
	if err := first.Logout(ctx, operator.Identity); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.assetAdmin.Grant(ctx, operator.Identity, access, character.ID, request, input); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("revoked bearer could read a grant receipt: %v", err)
	}
}
