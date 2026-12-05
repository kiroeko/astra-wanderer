package game

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

func TestPostgresQuestCreditsLateDefeatDuringOriginalParticipation(t *testing.T) {
	store := testStore(t)
	s, player, save := progressionFixture(t, store)
	ctx := t.Context()
	finishFixtureTutorial(t, store, player.AccountID)
	layout := *s.layouts[save.WorldMode]
	layout.Drop = nil
	const room, defeated = "patrol-room", 4
	member := RoomObservation{ID: room, WorldID: save.WorldID, Owner: player.AccountID, Mode: layout.Key, Personal: true, HasActor: true,
		Actor: combat.WithView(netcode.ActorState{ID: 1, X: save.Position.X, Z: save.Position.Z}, &combat.View{Health: 200})}
	patrol, _ := s.quests.Find("local-patrol")
	change := func(action questAction) quests.View {
		t.Helper()
		view, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (quests.View, error) {
			attempt := questAttemptForTest(t, ctx, tx, player.AccountID, patrol.Key)
			view, _, err := s.changeRoomQuestTx(ctx, tx, player.AccountID, "", action, member, patrol, "", attempt)
			return view, err
		})
		if err != nil {
			t.Fatal(err)
		}
		return view
	}
	capture := func(tick netcode.Tick) outbox.Message {
		t.Helper()
		var result outbox.Message
		effect := guardDropCommitter(func(_ context.Context, message outbox.Message) error {
			result = message
			return nil
		}, defeated, &layout, save.WorldID)
		batch := netcode.RoomEvents{Room: room, Epoch: 1, Tick: tick, OccurredAt: time.Now().UTC(),
			Members: []netcode.RoomMember{{Actor: 1, Principal: player.ID, State: netcode.MemberConnected}},
			Events: []netcode.WorldEvent{exploration.GuardDefeatEvent(
				netcode.WorldEvent{Kind: defeated, Target: combat.FirstGuardActor}, layout.Guards[0], 1, []netcode.ActorID{1}, 1)}}
		if err := effect(ctx, batch); err != nil || result.Kind != GuardDropKind {
			t.Fatalf("capture valid defeat: %v (%s)", err, result.Kind)
		}
		return result
	}
	apply := func(message outbox.Message) {
		t.Helper()
		if err := s.PersistGuardDrops(ctx, message); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(want int) {
		t.Helper()
		cursor, err := quests.ReadCursor(ctx, store.DB(), player.AccountID, patrol.Key)
		if err != nil || cursor.Count != want {
			t.Fatalf("expected count %d, got %+v (%v)", want, cursor, err)
		}
	}

	beforeEntering := capture(1)
	change(enterQuest)
	apply(beforeEntering)
	apply(capture(2))
	duringParticipation, deliveredAfterReentry := capture(3), capture(4)
	if view := change(exitQuest); view.Status != "accepted" || view.Count != 1 {
		t.Fatalf("exiting did not retain the patrol node and count: %+v", view)
	}
	betweenVisits := capture(5)
	apply(duringParticipation)
	expect(2)
	change(enterQuest)
	apply(deliveredAfterReentry)
	apply(deliveredAfterReentry)
	apply(betweenVisits)
	expect(3)

	oldAttempt := capture(6)
	change(exitQuest)
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, quests.AbandonTx(ctx, tx, player.AccountID, patrol.Key)
	}); err != nil {
		t.Fatal(err)
	}
	change(enterQuest)
	apply(oldAttempt)
	expect(0)
}
