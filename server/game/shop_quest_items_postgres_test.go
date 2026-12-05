package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/shop"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

func TestPostgresShopUsesExactBalanceAndAtomicReceipt(t *testing.T) {
	store := testStore(t)
	service, profile, _ := progressionFixture(t, store)
	ctx := t.Context()
	session := fixtureGameSession(t, store, profile.AccountID)
	user := session.Identity
	const credit = "duplicate-credit"
	const reward = "shop-bundle"
	start, err := (PlayerStart{}).WithShop([]shop.Offer{
		{Key: "bundle", Name: "Bundle", Currency: credit, Price: math.MaxUint64 - 3,
			Reward: assets.RewardBundle{Items: []assets.ItemStack{{Key: reward, Quantity: 2}}}},
		{Key: "voucher", Name: "Voucher", Currency: credit, Price: 3,
			Reward: assets.RewardBundle{Items: []assets.ItemStack{{Key: "market-voucher", Quantity: 1}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	service.shop = start.shop
	grantBackpackForTest(t, service, profile.AccountID, "shop-funds", assets.RewardBundle{
		Currencies: assets.WalletBalances{credit: math.MaxUint64}, Items: []assets.ItemStack{{Key: reward, Quantity: 998}}})

	type outcome struct {
		receipt shop.Exchange
		err     error
	}
	replies := make(chan outcome, 2)
	for range 2 {
		go func() {
			receipt, err := service.shop.Exchange(ctx, store.DB(), user, "bundle", "same-purchase")
			replies <- outcome{receipt, err}
		}()
	}
	first, repeat := <-replies, <-replies
	if first.err != nil || repeat.err != nil || !reflect.DeepEqual(first.receipt, repeat.receipt) ||
		len(first.receipt.Delivery.Items) != 0 || len(first.receipt.Delivery.Mail) != 1 ||
		len(first.receipt.Delivery.Mail[0].Attachments) != 1 || first.receipt.Delivery.Mail[0].Attachments[0].Quantity != 2 {
		t.Fatalf("exchange did not replay one full-precision purchase and overflow: %+v / %+v", first, repeat)
	}
	if _, err := service.shop.Exchange(ctx, store.DB(), user, "voucher", "same-purchase"); !errors.Is(err, postgres.ErrConflict) {
		t.Fatalf("a different offer reused the receipt: %v", err)
	}
	if _, err := service.shop.Exchange(ctx, store.DB(), user, "bundle", "insufficient"); !errors.Is(err, shop.ErrFunds) {
		t.Fatalf("purchase accepted with insufficient currency: %v", err)
	}

	if _, err := store.DB().ExecContext(ctx, `ALTER TABLE player_shop_exchanges ADD CONSTRAINT test_reject_shop_receipt
		CHECK (request_id<>'forced-shop-rollback')`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := store.DB().ExecContext(context.Background(), `ALTER TABLE player_shop_exchanges DROP CONSTRAINT test_reject_shop_receipt`); err != nil {
			t.Error(err)
		}
	})
	if _, err := service.shop.Exchange(ctx, store.DB(), user, "voucher", "forced-shop-rollback"); err == nil {
		t.Fatal("purchase succeeded after the receipt was rejected")
	}
	stock, err := backpack.Read(ctx, store.DB(), profile.AccountID)
	if err != nil || stock.Currencies[credit] != 3 || len(stock.Items) != 1 ||
		stock.Items[0].Key != reward || stock.Items[0].Quantity != 998 {
		t.Fatalf("failed purchase left balances or stock changed: %+v (%v)", stock, err)
	}
	closed := time.Now().Add(-time.Minute)
	offers := start.shop.Definitions()
	offers[0].EndsAt = &closed
	service.shop, err = shop.Resolve(offers, start.inventoryRules())
	if err != nil {
		t.Fatal(err)
	}
	if receipt, err := service.shop.Exchange(ctx, store.DB(), user, "bundle", "same-purchase"); err != nil || !reflect.DeepEqual(first.receipt, receipt) {
		t.Fatalf("closing the offer changed its saved receipt: %+v (%v)", receipt, err)
	}
	if _, err := service.shop.Exchange(ctx, store.DB(), user, "bundle", "after-close"); !errors.Is(err, shop.ErrClosed) {
		t.Fatalf("closed offer accepted an exchange: %v", err)
	}
	oversized := shop.Offer{Key: "oversized", Name: "Oversized", Currency: credit, Price: 1,
		Reward: assets.RewardBundle{Items: []assets.ItemStack{{Key: "oversized-stack", Quantity: assets.StackLimit + 1}}}}
	if _, err := (PlayerStart{}).WithShop([]shop.Offer{oversized}); !errors.Is(err, assets.ErrInvalid) {
		t.Fatalf("unclaimable offer passed authoring validation: %v", err)
	}
	// Simulate a grant policy change for one test item in the shared fixture.
	limits, err := json.Marshal(assets.DefaultInventoryRules().Limits)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO asset_inventory_settings (limits,items)
		VALUES ($1::jsonb,'{"market-voucher":{"category":"material","grant_disabled":true}}')
		ON CONFLICT (singleton) DO UPDATE SET items=asset_inventory_settings.items || EXCLUDED.items`, limits); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := store.DB().ExecContext(context.Background(), `UPDATE asset_inventory_settings
			SET items=items-'market-voucher' WHERE singleton`); err != nil {
			t.Error(err)
		}
	})
	if _, err := service.shop.Exchange(ctx, store.DB(), user, "voucher", "ungrantable-offer"); !errors.Is(err, assets.ErrInvalid) {
		t.Fatalf("the shared reward path accepted an ungrantable offer: %v", err)
	}
	stock, err = backpack.Read(ctx, store.DB(), profile.AccountID)
	if err != nil || stock.Currencies[credit] != 3 {
		t.Fatalf("ungrantable offer charged the account: %+v (%v)", stock, err)
	}
	mail, err := assets.ReadMail(ctx, store.DB(), profile.ID, 0)
	if err != nil || len(mail) != 1 || mail[0].ID != first.receipt.Delivery.Mail[0].ID {
		t.Fatalf("ungrantable offer wrote an attachment: %+v (%v)", mail, err)
	}
	api, err := backend.NewAPI(store, &backend.Rooms{}, backend.APIOptions{Templates: service.templates.Public()})
	if err != nil {
		t.Fatal(err)
	}
	service.RegisterRoutes(api)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/player-save/shop/bundle/exchange", nil)
	req.Header.Set("Authorization", "Bearer "+session.AccessToken)
	req.Header.Set("Idempotency-Key", "same-purchase")
	out := httptest.NewRecorder()
	api.ServeHTTP(out, req)
	var replay shop.Exchange
	if out.Code != http.StatusOK || json.Unmarshal(out.Body.Bytes(), &replay) != nil || !reflect.DeepEqual(replay, first.receipt) {
		t.Fatalf("the exchange endpoint changed the saved receipt: %d %s", out.Code, out.Body)
	}
}

func TestPostgresQuestItemChecksConsumptionAndRetry(t *testing.T) {
	store := testStore(t)
	service, player, save := progressionFixture(t, store)
	ctx := t.Context()
	finishFixtureTutorial(t, store, player.AccountID)
	quest := quests.Definition{Key: "bridge-supplies", Name: "Bridge supplies", Kind: "side",
		Reward: &quests.Reward{Items: []assets.ItemStack{{Key: "quest-completion-prize", Quantity: 1}}},
		Steps: []quests.Step{
			{Key: "present", Mode: save.WorldMode, RequiredItems: []quests.StepItem{
				{Key: "quest-rope", Quantity: 2, Consume: true}, {Key: "quest-pass", Quantity: 1}}},
			{Key: "submit", Mode: save.WorldMode, RequiredItems: []quests.StepItem{{Key: "quest-pass", Quantity: 1, Consume: true}}},
		}}
	service.quests = append(service.quests, quest)
	_, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		if err := quests.AcceptTx(ctx, tx, player.AccountID, quest); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, quests.ParticipateTx(ctx, tx, player.AccountID, quest.Key, true)
	})
	if err != nil {
		t.Fatal(err)
	}
	attempt := questAttemptForTest(t, ctx, store.DB(), player.AccountID, quest.Key)
	member := RoomObservation{ID: "item-quest-room", WorldID: save.WorldID, Owner: player.AccountID,
		Mode: save.WorldMode, Personal: true, HasActor: true,
		Actor: combat.WithView(netcode.ActorState{ID: 1}, &combat.View{Health: 10, MaxHealth: 10})}
	complete := func(step string, abort error) (quests.View, error) {
		return postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (quests.View, error) {
			view, _, err := service.changeRoomQuestTx(ctx, tx, player.AccountID, step, completeQuestStep, member, quest, "", attempt)
			if err != nil {
				return view, err
			}
			return view, abort
		})
	}
	assertStock := func(ropes, pass, prize int64) {
		t.Helper()
		items, err := assets.ReadItems(ctx, store.DB(), player.ID)
		if err != nil || quantityForTest(items, "quest-rope") != ropes || quantityForTest(items, "quest-pass") != pass ||
			quantityForTest(items, "quest-completion-prize") != prize {
			t.Fatalf("wrong quest stock: %+v (%v)", items, err)
		}
	}
	grantBackpackForTest(t, service, player.AccountID, "rope", assets.RewardBundle{Items: []assets.ItemStack{{Key: "quest-rope", Quantity: 2}}})
	if _, err := complete("present", nil); !errors.Is(err, quests.ErrItemsMissing) {
		t.Fatalf("missing condition item: %v", err)
	}
	assertStock(2, 0, 0)
	grantBackpackForTest(t, service, player.AccountID, "pass", assets.RewardBundle{Items: []assets.ItemStack{{Key: "quest-pass", Quantity: 1}}})
	for range 2 {
		if view, err := complete("present", nil); err != nil || view.Current == nil || view.Current.Key != "submit" {
			t.Fatalf("consumption or step retry failed: %+v (%v)", view, err)
		}
	}
	assertStock(0, 1, 0)
	rollback := errors.New("abort after fulfillment")
	if _, err := complete("submit", rollback); !errors.Is(err, rollback) {
		t.Fatalf("abort did not reach the transaction boundary: %v", err)
	}
	assertStock(0, 1, 0)
	for range 2 {
		if view, err := complete("submit", nil); err != nil || view.Status != "completed" || view.RewardReceipt == nil {
			t.Fatalf("quest reward and item did not commit together: %+v (%v)", view, err)
		}
	}
	assertStock(0, 0, 1)
}

func TestPostgresQuestUniqueDeliverySurvivesMainRestart(t *testing.T) {
	store := testStore(t)
	service, player, save := progressionFixture(t, store)
	ctx := t.Context()
	finishFixtureTutorial(t, store, player.AccountID)
	key := "bridge-key-" + strings.ToLower(rand.Text())
	definition := assets.ItemDefinition{Category: assets.Important}
	service.inventory.Items[key] = definition
	limits, err := json.Marshal(service.inventory.Limits)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO asset_inventory_settings (limits,items)
		VALUES ($1::jsonb,jsonb_build_object($2::text,jsonb_build_object('category',$3::text)))
		ON CONFLICT (singleton) DO UPDATE SET items=asset_inventory_settings.items || EXCLUDED.items`, limits, key, definition.Category); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := postgres.InTx(cleanup, store.DB(), func(tx *sql.Tx) (struct{}, error) {
			if err := assets.PurgeCharactersTx(cleanup, tx, []string{player.ID}); err != nil {
				return struct{}{}, err
			}
			_, err := tx.ExecContext(cleanup, `UPDATE asset_inventory_settings SET items=items-$1::text WHERE singleton`, key)
			return struct{}{}, err
		}); err != nil {
			t.Error(err)
		}
	})
	quest, _ := service.quests.Find("npc-test")
	quest.Key = "restore-bridge"
	quest.Steps = []quests.Step{
		{Key: "show", Mode: save.WorldMode, RequiredItems: []quests.StepItem{{Key: key, Quantity: 1}}},
		{Key: "deliver", Mode: save.WorldMode, RequiredItems: []quests.StepItem{{Key: key, Quantity: 1, Consume: true},
			{Key: "quest-rope", Quantity: 1, Consume: true}}},
		{Key: "finish", Mode: save.WorldMode},
	}
	service.quests = append(service.quests, quest)
	member := RoomObservation{ID: "home", WorldID: save.WorldID, Mode: save.WorldMode, Personal: true,
		Owner: player.AccountID, HasActor: true, Actor: combat.WithView(netcode.ActorState{ID: 1, X: save.Position.X,
			Y: save.Position.Y, Z: save.Position.Z}, &combat.View{Health: 100, MaxHealth: 100})}
	rollback := errors.New("abort quest delivery")
	act := func(action questAction, step string, attempt int64, abort, want error) quests.View {
		t.Helper()
		view, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (quests.View, error) {
			view, _, err := service.changeRoomQuestTx(ctx, tx, player.AccountID, step, action, member, quest, "npc-start", attempt)
			if err == nil {
				err = abort
			}
			return view, err
		})
		if !errors.Is(err, want) {
			t.Fatalf("quest action %d at %s: got %v, want %v", action, step, err, want)
		}
		return view
	}
	grantBackpackForTest(t, service, player.AccountID, "bridge-first", assets.RewardBundle{Items: []assets.ItemStack{
		{Key: key, Quantity: 1}, {Key: "quest-rope", Quantity: 1},
	}})
	first := act(enterQuest, "", 0, nil, nil)
	act(completeQuestStep, "show", first.Attempt, nil, nil)
	act(completeQuestStep, "deliver", first.Attempt, rollback, rollback)
	if deliveries, err := quests.ReadItemDeliveries(ctx, store.DB(), player.AccountID); err != nil || len(deliveries) != 0 {
		t.Fatalf("rolled back delivery was recorded: %+v (%v)", deliveries, err)
	}
	act(completeQuestStep, "deliver", first.Attempt, nil, nil)
	reset := act(exitQuest, "", first.Attempt, nil, nil)
	act(enterQuest, "", reset.Attempt, nil, nil)
	act(completeQuestStep, "show", reset.Attempt, nil, nil)
	act(completeQuestStep, "deliver", reset.Attempt, nil, quests.ErrItemsMissing)
	grantBackpackForTest(t, service, player.AccountID, "bridge-second", assets.RewardBundle{Items: []assets.ItemStack{{Key: "quest-rope", Quantity: 1}}})
	act(completeQuestStep, "deliver", reset.Attempt, nil, nil)
	if view := act(completeQuestStep, "finish", reset.Attempt, nil, nil); view.Status != "completed" {
		t.Fatalf("replayed quest did not finish: %+v", view)
	}
	deliveries, err := quests.ReadItemDeliveries(ctx, store.DB(), player.AccountID)
	if err != nil || !reflect.DeepEqual(deliveries, []quests.ItemDelivery{{Quest: quest.Key, Step: "deliver", Item: key}}) {
		t.Fatalf("unexpected delivery records: %+v (%v)", deliveries, err)
	}
}

func grantBackpackForTest(t *testing.T, service *Service, account, key string, reward assets.RewardBundle) {
	t.Helper()
	ctx := t.Context()
	_, err := postgres.InTx(ctx, service.Store.DB(), func(tx *sql.Tx) (assets.Delivery, error) {
		writer, err := backpack.LockTx(ctx, tx, account)
		if err != nil {
			return assets.Delivery{}, err
		}
		return writer.Deliver(ctx, assets.GoldCurrency, "gameplay-test", key, reward)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func quantityForTest(items []assets.ItemStack, key string) int64 {
	for _, item := range items {
		if item.Key == key {
			return item.Quantity
		}
	}
	return 0
}
