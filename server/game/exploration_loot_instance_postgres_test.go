package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

func TestPostgresGroundDropsReopenWithWorldAndMap(t *testing.T) {
	store := testStore(t)
	s, owner, save := progressionFixture(t, store)
	_, guest, guestSave := progressionFixture(t, store)
	_, late, _ := progressionFixture(t, store)
	ctx := t.Context()
	layout := *s.layouts[save.WorldMode]
	const kind = 4
	place := lootLocation{room: "drop-instance", mapKey: layout.Key, worldID: save.WorldID, epoch: 15}
	batch := netcode.RoomEvents{Room: place.room, Epoch: place.epoch, OccurredAt: time.Now().UTC(),
		Members: []netcode.RoomMember{
			{Principal: owner.ID, Actor: 1, State: netcode.MemberConnected},
			{Principal: guest.ID, Actor: 2, State: netcode.MemberReconnecting},
			{Principal: late.ID, State: netcode.MemberReserved},
		}}
	point := layout.Guards[0]
	batch.Events = []netcode.WorldEvent{exploration.GuardDefeatEvent(
		netcode.WorldEvent{Kind: kind, Target: combat.FirstGuardActor}, point, 1, []netcode.ActorID{1}, 1)}
	stage := func(tick netcode.Tick) {
		t.Helper()
		batch.Tick = tick
		submit := func(ctx context.Context, message outbox.Message) error {
			for range 2 {
				if err := s.PersistGuardDrops(ctx, message); err != nil {
					return err
				}
			}
			return nil
		}
		if err := guardDropCommitter(submit, kind, &layout, save.WorldID)(ctx, batch); err != nil {
			t.Fatal(err)
		}
	}
	stage(10)
	actor := combat.WithView(netcode.ActorState{X: point.X, Z: point.Z}, &combat.View{Health: 100})
	visible := func(location lootLocation, profile characters.Profile, count int) []exploration.Loot {
		t.Helper()
		view, err := s.nearbyLoot(ctx, location, profile, actor, layout.InterestGrid())
		if err != nil || len(view.Drops) != count {
			t.Fatalf("unexpected inventory at %s/%d for %s: %+v (%v)", location.room, location.epoch, profile.ID, view.Drops, err)
		}
		return view.Drops
	}
	ownerDrop := visible(place, owner, 1)[0]
	guestDrop := visible(place, guest, 1)[0]
	visible(place, late, 0)
	if ownerDrop.ID == guestDrop.ID || ownerDrop.Item != guestDrop.Item {
		t.Fatalf("seats did not receive individual copies: %+v vs %+v", ownerDrop, guestDrop)
	}
	claim := func(location lootLocation, profile characters.Profile, id string, expected error) exploration.PickupReceipt {
		t.Helper()
		receipt, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (exploration.PickupReceipt, error) {
			return claimLoot(ctx, tx, location, profile, id)
		})
		if !errors.Is(err, expected) {
			t.Fatalf("claim returned %v, wanted %v", err, expected)
		}
		return receipt
	}
	claim(place, guest, ownerDrop.ID, postgres.ErrNotFound)
	reopened := place
	reopened.room, reopened.epoch = "replacement-instance", 16
	if restored := visible(reopened, guest, 1)[0]; restored != guestDrop {
		t.Fatalf("reopening the map changed the personal drop: %+v", restored)
	}
	wrong := reopened
	wrong.mapKey = "side-map"
	visible(wrong, guest, 0)
	claim(wrong, guest, guestDrop.ID, postgres.ErrNotFound)
	wrong.mapKey, wrong.worldID = reopened.mapKey, guestSave.WorldID
	visible(wrong, guest, 0)
	claim(wrong, guest, guestDrop.ID, postgres.ErrNotFound)
	empty, err := store.Inventory(ctx, guest.AccountID, guest.ID)
	if err != nil || len(empty.Items) != 0 {
		t.Fatalf("a rejected pickup changed the inventory: %+v (%v)", empty, err)
	}
	actor.X = point.X
	stock, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	full := assets.ItemStack{Key: guestDrop.Item.Key, Quantity: assets.StackLimit}
	if err := stock.CreditReward(ctx, guest.ID, "fixture", "fill-pickup", nil, full); err != nil {
		t.Fatal(err)
	}
	claim(place, guest, guestDrop.ID, assets.ErrInventoryLimit)
	visible(place, guest, 1)
	if mail, err := assets.ReadMail(ctx, store.DB(), guest.ID, 0); err != nil || len(mail) != 0 {
		t.Fatalf("ground pickup produced mail: %+v (%v)", mail, err)
	}
	if spent, err := stock.Spend(ctx, guest.ID, "fixture", "clear-pickup", nil, full); err != nil || !spent {
		t.Fatalf("could not free ground pickup space: %t (%v)", spent, err)
	}
	first := claim(reopened, guest, guestDrop.ID, nil)
	if err := store.SaveCharacter(ctx, guest.AccountID, guest.ID, guest.Revision, json.RawMessage(`{"level":2}`)); err != nil {
		t.Fatal(err)
	}
	guest, err = characters.ReadOwned(ctx, store.DB(), guest.AccountID, guest.ID)
	if err != nil {
		t.Fatal(err)
	}
	if repeat := claim(place, guest, guestDrop.ID, nil); repeat != first {
		t.Fatalf("retry returned a different receipt: %+v, %+v", first, repeat)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE exploration_drops SET expires_at=clock_timestamp()-interval '1 second' WHERE id=$1`,
		ownerDrop.ID); err != nil {
		t.Fatal(err)
	}
	visible(place, owner, 0)
	claim(reopened, owner, ownerDrop.ID, exploration.ErrLootExpired)
	if err := s.PruneExpiredLoot(ctx); err != nil {
		t.Fatal(err)
	}
	claim(place, owner, ownerDrop.ID, postgres.ErrNotFound)
	claim(place, guest, guestDrop.ID, nil)
	layout.DropAudience = exploration.DropForFinisher
	stage(11)
	visible(place, owner, 1)
	visible(place, guest, 0)
	visible(place, late, 0)
	bag, err := store.Inventory(ctx, guest.AccountID, guest.ID)
	if err != nil || len(bag.Items) != 1 || bag.Items[0] != guestDrop.Item {
		t.Fatalf("picking up after reopening did not credit exactly once: %+v %v", bag, err)
	}
}
