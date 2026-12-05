package game

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresQuestAndDungeonCompeteForOneActivitySlot(t *testing.T) {
	store := testStore(t)
	service, player, save := progressionFixture(t, store)
	finishFixtureTutorial(t, store, player.AccountID)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	main, _ := service.quests.Find("npc-test")
	restricted := main
	restricted.Key, restricted.Kind, restricted.LockTravel = "restricted-journey", "side", true
	service.quests = append(service.quests, restricted)
	const dungeon = "slot-trial"
	service.SetActivities([]Activity{{Key: dungeon, ActivityRule: ActivityRule{Solo: true, Dungeon: &dungeons.Rule{}}}})
	room := directory.RoomView{ID: "slot-trial-instance", CreateRoom: directory.CreateRoom{Mode: dungeon}}
	member := RoomObservation{ID: "world", WorldID: save.WorldID, Mode: save.WorldMode, Personal: true,
		Owner: player.AccountID, HasActor: true, Actor: combat.WithView(netcode.ActorState{ID: 1, X: save.Position.X,
			Y: save.Position.Y, Z: save.Position.Z}, &combat.View{Health: 100, MaxHealth: 100})}
	questAction := func(quest quests.Definition, action questAction, attempt int64) (quests.View, error) {
		return postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (quests.View, error) {
			view, _, err := service.changeRoomQuestTx(ctx, tx, player.AccountID, "", action, member, quest, "npc-start", attempt)
			return view, err
		})
	}
	reserve := func() (admission.ReservationPreparation, error) {
		return service.PrepareDungeonReservation(ctx, room, []admission.Member{{Account: player.AccountID, Character: player.ID}}, "")
	}
	started, err := questAction(restricted, enterQuest, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := questAction(main, enterQuest, 0); !errors.Is(err, errQuestActivity) {
		t.Fatalf("main quest displaced the earlier restricted quest: %v", err)
	}
	if _, err := reserve(); !errors.Is(err, errQuestActivity) {
		t.Fatalf("dungeon displaced the earlier restricted quest: %v", err)
	}
	if _, err := questAction(restricted, exitQuest, started.Attempt); err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	questResult := make(chan error, 1)
	type reservationResult struct {
		preparation admission.ReservationPreparation
		err         error
	}
	dungeonResult := make(chan reservationResult, 1)
	go func() {
		<-start
		_, err := questAction(restricted, enterQuest, started.Attempt)
		questResult <- err
	}()
	go func() {
		<-start
		preparation, err := reserve()
		dungeonResult <- reservationResult{preparation, err}
	}()
	close(start)
	questErr, entered := <-questResult, <-dungeonResult
	switch {
	case questErr == nil && errors.Is(entered.err, errQuestActivity):
		if _, err := questAction(restricted, exitQuest, started.Attempt); err != nil {
			t.Fatal(err)
		}
	case entered.err == nil && errors.Is(questErr, errDungeonActivity):
		entered.preparation.Release()
	default:
		t.Fatalf("exactly one activity should win: quest=%v dungeon=%v", questErr, entered.err)
	}
	preparation, err := reserve()
	if err != nil {
		t.Fatal(err)
	}
	defer preparation.Release()
	if _, err := questAction(main, enterQuest, 0); !errors.Is(err, errDungeonActivity) {
		t.Fatalf("main quest ignored an in-progress dungeon reservation: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, "UPDATE dungeon_entry_reservations SET expires_at=clock_timestamp() WHERE account_id=$1", player.AccountID); err != nil {
		t.Fatal(err)
	}
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, preparation.Complete(ctx, tx)
	}); !errors.Is(err, postgres.ErrConflict) {
		t.Fatalf("expired dungeon reservation could still commit: %v", err)
	}
	if _, err := questAction(main, enterQuest, 0); err != nil {
		t.Fatalf("expired reservation still held the slot: %v", err)
	}
}
