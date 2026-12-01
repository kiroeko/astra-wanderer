package game

import (
	"context"
	"crypto/rand"
	"errors"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

func TestPostgresDungeonDirectResultReplayAndIndependentCredit(t *testing.T) {
	store := testStore(t)
	service, online, _ := progressionFixture(t, store)
	_, fullWallet, _ := progressionFixture(t, store)
	_, reconnecting, _ := progressionFixture(t, store)
	_, reservation, _ := progressionFixture(t, store)
	ctx := t.Context()
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	if err := bag.CreditReward(ctx, fullWallet.ID, "fixture", rand.Text(),
		assets.WalletAmounts{"gold": assets.MaxWalletBalance}, assets.ItemStack{}); err != nil {
		t.Fatal(err)
	}

	rule := &DungeonReward{Delivery: DungeonRewardDirect, Grant: DungeonAssets{
		Currencies: assets.WalletAmounts{"gold": 3}, Item: assets.ItemStack{Key: "medal", Quantity: 2}}}
	batch := netcode.RoomEvents{Room: rand.Text(), Epoch: 42, Tick: 200, OccurredAt: time.Now().UTC(),
		Members: []netcode.RoomMember{
			{Actor: 1, Principal: online.ID, State: netcode.MemberConnected},
			{Actor: 2, Principal: fullWallet.ID, State: netcode.MemberConnected},
			{Actor: 3, Principal: reconnecting.ID, State: netcode.MemberReconnecting},
			{Actor: 0, Principal: reservation.ID, State: netcode.MemberReserved},
		}, Events: []netcode.WorldEvent{{Kind: combat.DungeonClearedEvent}}}
	var message outbox.Message
	commit := DungeonClearCommitter(func(_ context.Context, staged outbox.Message) error {
		message = staged
		return nil
	}, "trial-direct", rule)
	if err := commit(ctx, batch); err != nil {
		t.Fatal(err)
	}
	if err := service.PersistDungeonClear(ctx, message); !errors.Is(err, assets.ErrBalanceLimit) {
		t.Fatalf("expected one deferred credit, got %v", err)
	}
	read := func(character string) *DungeonCompletionView {
		t.Helper()
		view, err := readDungeonCompletion(ctx, store.DB(), batch.Room, "trial-direct", batch.Epoch, character)
		if err != nil || view == nil {
			t.Fatalf("the completion was not preserved: %+v (%v)", view, err)
		}
		return view
	}
	onlineView, fullView := read(online.ID), read(fullWallet.ID)
	if onlineView.Reward == nil || onlineView.Reward.Receipt == nil || fullView.Reward == nil ||
		fullView.Reward.Receipt != nil || read(reconnecting.ID).Reward != nil || read(reservation.ID).Reward != nil {
		t.Fatal("a single delayed credit changed clearance or another player's entitlement")
	}
	if spent, err := bag.Spend(ctx, fullWallet.ID, "fixture", rand.Text(), assets.WalletAmounts{"gold": 3}, assets.ItemStack{}); err != nil || !spent {
		t.Fatalf("free space for the delayed credit: %t (%v)", spent, err)
	}
	for range 2 {
		if err := service.PersistDungeonClear(ctx, message); err != nil {
			t.Fatal(err)
		}
	}
	onlineBag, err := store.Inventory(ctx, online.AccountID, online.ID)
	otherBag, otherErr := store.Inventory(ctx, fullWallet.AccountID, fullWallet.ID)
	if err != nil || otherErr != nil || onlineBag.Currencies["gold"] != 3 || otherBag.Currencies["gold"] != assets.MaxWalletBalance ||
		len(onlineBag.Items) != 1 || onlineBag.Items[0].Quantity != 2 || len(otherBag.Items) != 1 || otherBag.Items[0].Quantity != 2 ||
		read(online.ID).Reward.Receipt.ID != onlineView.Reward.Receipt.ID {
		t.Fatalf("replaying the completion changed a committed award: %+v (%v) / %+v (%v)", onlineBag, err, otherBag, otherErr)
	}

	batch.Tick++
	if err := commit(ctx, batch); err != nil {
		t.Fatal(err)
	}
	if err := service.PersistDungeonClear(ctx, message); !errors.Is(err, postgres.ErrConflict) {
		t.Fatalf("a different release tick was allowed to overwrite the completion: %v", err)
	}
}
