package game

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type foodTestSeat struct{ *questEntryTestRoom }

func (seat foodTestSeat) WithMemberTransition(_ context.Context, room string, caller identity.Identity, character string, run func(ExplorationSeat) error) error {
	return seat.WithMember(room, caller, character, run)
}

func TestPostgresFoodEffectCommitsAndRecoversAcrossMaps(t *testing.T) {
	store := testStore(t)
	s, owner, save := progressionFixture(t, store)
	ctx, db := t.Context(), store.DB()
	finishFixtureTutorial(t, store, owner.AccountID)
	s.worldPolicies = map[string]WorldPolicy{save.WorldMode: {Lifetime: WorldPermanent, RecordChanges: true}}
	ally, err := store.CreateCharacter(ctx, owner.AccountID, "Ally", owner.Template, json.RawMessage(`{"level":1}`))
	if err != nil {
		t.Fatal(err)
	}
	team, err := formations.Read(ctx, db, owner.AccountID, "")
	if err != nil {
		t.Fatal(err)
	}
	team.Characters = []string{owner.ID, ally.ID}
	if _, err := postgres.InTx(ctx, db, func(tx *sql.Tx) (formations.Preset, error) {
		return formations.SaveTx(ctx, tx, owner.AccountID, team)
	}); err != nil {
		t.Fatal(err)
	}
	revision, err := formations.Revision(ctx, db, owner.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	seat := foodTestSeat{&questEntryTestRoom{profile: owner, member: RoomObservation{ID: "food-source", Mode: save.WorldMode,
		Owner: owner.AccountID, WorldID: save.WorldID, Personal: true, HasActor: true, Actor: netcode.ActorState{ControlledBy: 1}}}}
	s.Exploration = seat
	progress := combat.FormationProgress{ID: team.ID, Active: owner.ID, Slots: team.Characters, Revision: revision,
		Health: map[string]int32{owner.ID: 137, ally.ID: 0}}
	applyFails, applications := true, 0
	s.SignalRoom = func(_ context.Context, room, signal string, payload []byte) ([]byte, error) {
		command, valid := combat.DecodeCharacterEffectCommand(payload)
		if !valid || room != seat.member.ID || signal != combat.CharacterEffectSignal {
			t.Fatalf("wrong food signal: %s %s %s", room, signal, payload)
		}
		if command.Phase == combat.FormationRelease {
			return nil, nil
		}
		if !command.InCombat {
			t.Fatal("the egg lost its in-combat permission")
		}
		if command.Revision == 0 {
			result := combat.CharacterEffectResult(command, combat.CharacterEffectTarget{FormationProgress: progress, MaxHealth: 64})
			if result.Rejected {
				return nil, netcode.ErrSignalRejected
			}
			return result.Payload, nil
		}
		if applyFails {
			return nil, context.DeadlineExceeded
		}
		if command.Health != 64 || command.Formation != team.ID || command.Revision <= progress.Revision {
			t.Fatalf("wrong applied food effect: %+v", command)
		}
		progress.Health[ally.ID], progress.Revision = command.Health, command.Revision
		applications++
		return nil, nil
	}
	bag, err := assets.NewRepository(db, assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	if err := bag.CreditReward(ctx, owner.ID, "test", "food-stock", nil, assets.ItemStack{Key: "sun-egg", Quantity: 2}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		quantity, err := assets.ReadItemQuantity(cleanup, db, owner.ID, "sun-egg")
		if err != nil {
			t.Error(err)
			return
		}
		if quantity > 0 {
			if removed, err := bag.Spend(cleanup, owner.ID, "fixture-cleanup", "food-stock", nil,
				assets.ItemStack{Key: "sun-egg", Quantity: quantity}); err != nil || !removed {
				t.Errorf("clear fixture food: %t (%v)", removed, err)
			}
		}
	})
	quantity := func(want int64) {
		t.Helper()
		if amount, err := assets.ReadItemQuantity(ctx, db, owner.ID, "sun-egg"); err != nil || amount != want {
			t.Fatalf("food stock is %d, want %d (%v)", amount, want, err)
		}
	}
	call := func(key, character string) (json.RawMessage, error) {
		return s.useFood(ctx, seat.member.ID, identity.Identity{Account: identity.Account{ID: owner.AccountID}},
			foodRequest{Seat: owner.ID, Item: "sun-egg", Character: character}, key)
	}
	if _, err := call("target-living", owner.ID); !errors.Is(err, errFoodTarget) {
		t.Fatalf("accepted a living target: %v", err)
	}
	seat.member.Mode = "forest-trial"
	if _, err := call("in-dungeon", ally.ID); !errors.Is(err, errFoodContext) {
		t.Fatalf("accepted food outside the permanent world: %v", err)
	}
	seat.member.Mode = save.WorldMode
	if _, err := db.ExecContext(ctx, `ALTER TABLE player_food_actions ADD CONSTRAINT reject_test_food_receipt CHECK (request_id <> 'food-injected-failure')`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.ExecContext(context.Background(), `ALTER TABLE player_food_actions DROP CONSTRAINT reject_test_food_receipt`); err != nil {
			t.Error(err)
		}
	})
	if _, err := call("food-injected-failure", ally.ID); err == nil {
		t.Fatal("committed the food action without its receipt")
	}
	quantity(2)
	if health, err := combat.ReadHealth(ctx, db, owner.AccountID, ally.ID); err != nil || health != nil {
		t.Fatalf("failed food use left vitals behind: %v (%v)", health, err)
	}
	if buffs, err := combat.ReadTimedBuffs(ctx, db, owner.AccountID); err != nil || len(buffs) != 0 {
		t.Fatalf("failed food use left a restriction behind: %+v (%v)", buffs, err)
	}
	if _, err := call("revive-ally", ally.ID); !errors.Is(err, errFoodProjection) {
		t.Fatalf("committed effect returned an ambiguous result: %v", err)
	}
	quantity(1)
	stale := combat.WithView(seat.member.Actor, &combat.View{CharacterId: owner.ID, Health: 137, MaxHealth: 200})
	stale.SeatData, err = json.Marshal(progress)
	if err != nil {
		t.Fatal(err)
	}
	source := directory.RoomView{ID: seat.member.ID, WorldID: save.WorldID, Owner: owner.AccountID,
		CreateRoom: directory.CreateRoom{Mode: save.WorldMode, Personal: true}}
	if _, err := postgres.InTx(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, s.SavePlayerActor(ctx, tx, source, owner, stale, true)
	}); err != nil {
		t.Fatal(err)
	}
	if health, err := combat.ReadHealth(ctx, db, owner.AccountID, ally.ID); err != nil || health == nil || *health != 64 {
		t.Fatalf("a stale exit checkpoint overwrote the committed revival: %v (%v)", health, err)
	}
	applyFails = false
	if err := s.SyncFormationBeforePassage(ctx, seat.member.ID, owner.AccountID); err != nil || applications != 1 {
		t.Fatalf("passage did not apply the committed effect: %d (%v)", applications, err)
	}
	first, err := call("revive-ally", ally.ID)
	var receipt foodReceipt
	if err != nil || json.Unmarshal(first, &receipt) != nil || receipt.Health != 64 || receipt.Buff.Character != ally.ID ||
		time.Until(receipt.Buff.ExpiresAt) < 175*time.Second || time.Until(receipt.Buff.ExpiresAt) > 181*time.Second {
		t.Fatalf("wrong food receipt: %s (%v)", first, err)
	}
	seat.member.ID, seat.member.Mode = "food-destination", "forest-chamber"
	replay, err := call("revive-ally", ally.ID)
	if err != nil || !bytes.Equal(first, replay) || applications != 1 {
		t.Fatalf("retry after passage did not reuse the same outcome: %s (%v)", replay, err)
	}
	if _, err := call("revive-ally", owner.ID); !errors.Is(err, postgres.ErrConflict) {
		t.Fatalf("same key accepted a different target: %v", err)
	}
	progress.Health[ally.ID] = 0
	if _, err := call("too-soon", ally.ID); !errors.Is(err, combat.ErrBuffActive) {
		t.Fatalf("crossing a map after another defeat bypassed the cooldown: %v", err)
	}
	quantity(1)
	if buffs, err := combat.ReadTimedBuffs(ctx, db, owner.AccountID); err != nil || len(buffs) != 1 ||
		!buffs[0].ExpiresAt.Equal(receipt.Buff.ExpiresAt) {
		t.Fatalf("rules changed the original expiry: %+v (%v)", buffs, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE player_character_buffs SET expires_at=clock_timestamp() WHERE character_id=$1`, ally.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := call("allowed-again", ally.ID); err != nil {
		t.Fatalf("an expired restriction prevented revival: %v", err)
	}
	quantity(0)
}
