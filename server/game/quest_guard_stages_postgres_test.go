package game

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresQuestGuardStageFollowsPersistedNodeAndFiltersDefeats(t *testing.T) {
	s, owner, quest := stageQuestFixture(t)
	ctx := t.Context()
	mode := quest.RoomVariant
	transact := func(apply func(*sql.Tx) error) {
		t.Helper()
		if _, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) { return struct{}{}, apply(tx) }); err != nil {
			t.Fatal(err)
		}
	}
	room := directory.RoomView{ID: "stage-room", Owner: owner.AccountID, CreateRoom: directory.CreateRoom{Mode: mode, Unlisted: true}}
	admit := func() combat.ActivityPolicy {
		t.Helper()
		raw, err := s.PreparePlayerAdmission(ctx, room, owner, []byte(`{}`))
		var profile combat.PlayerProfile
		if err != nil || json.Unmarshal(raw, &profile) != nil || profile.Activity == nil || profile.Activity.GuardStage == nil {
			t.Fatalf("admission lost the saved quest stage: %s (%v)", raw, err)
		}
		return *profile.Activity
	}
	first := admit()
	if !first.GuardStage.Allows(1) || first.GuardStage.Allows(2) {
		t.Fatalf("wrong opening guard placement: %+v", first)
	}
	observation := RoomObservation{ID: room.ID, Mode: mode, Owner: owner.AccountID, HasActor: true,
		Actor: combat.WithView(netcode.ActorState{ID: 1}, &combat.View{Health: 100, MaxHealth: 100})}
	action := func(step string, command questAction) combat.ActivityPolicy {
		t.Helper()
		var policy combat.ActivityPolicy
		transact(func(tx *sql.Tx) error {
			var err error
			attempt := questAttemptForTest(t, ctx, tx, owner.AccountID, quest.Key)
			_, policy, err = s.changeRoomQuestTx(ctx, tx, owner.AccountID, step, command, observation, quest, "", attempt)
			return err
		})
		return policy
	}
	action("intro", startQuestDialogue)
	fight := action("intro", completeQuestStep)
	if fight.Revision <= first.Revision || fight.GuardStage == nil || fight.GuardStage.Allows(1) || !fight.GuardStage.Allows(2) {
		t.Fatalf("completing dialogue did not select the next guard: %+v", fight)
	}
	if retry := action("intro", completeQuestStep); retry.Revision != fight.Revision || retry.GuardStage == nil || !retry.GuardStage.Allows(2) {
		t.Fatalf("retry did not expose the current stage for a missed room update: %+v", retry)
	}
	transact(func(tx *sql.Tx) error { return s.SavePlayerActor(ctx, tx, room, owner, observation.Actor, true) })
	if again := admit(); again.Revision < fight.Revision || !again.GuardStage.Allows(2) || again.GuardStage.Allows(1) {
		t.Fatalf("re-entry did not reproduce the committed node: %+v", again)
	}
	defeat := func(id netcode.ActorID, spawn string) {
		t.Helper()
		reward := exploration.GuardRewards{MapKey: mode, Room: room.ID, Epoch: 3, Tick: 10, OccurredAt: time.Now().UTC(),
			Defeats: []exploration.GuardDefeat{{Guard: id, Spawn: spawn, Contributors: []string{owner.ID}}}}
		transact(func(tx *sql.Tx) error { return s.recordDefeatProgress(ctx, tx, reward) })
	}
	defeat(combat.FirstGuardActor, "opening-guard")
	cursors, err := quests.ReadCursors(ctx, s.Store.DB(), owner.AccountID)
	if err != nil || cursors[quest.Key].Count != 0 {
		t.Fatalf("a guard from the prior stage credited the new objective: %+v (%v)", cursors[quest.Key], err)
	}
	defeat(combat.FirstGuardActor+1, "next-guard")
	end := action("fight", completeQuestStep)
	if end.Revision <= fight.Revision || end.GuardStage == nil || len(end.GuardStage.Enabled) != 0 {
		t.Fatalf("the last scene did not hide all stage guards: %+v", end)
	}
}

func TestPostgresQuestRoomProjectionRecoversAfterInterruptedDelivery(t *testing.T) {
	s, owner, quest := stageQuestFixture(t)
	ctx := t.Context()
	const roomID = "stage-recovery"
	room := directory.RoomView{ID: roomID, Owner: owner.AccountID, CreateRoom: directory.CreateRoom{Mode: quest.RoomVariant, Unlisted: true}}
	if _, err := s.PreparePlayerAdmission(ctx, room, owner, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	cursor, err := quests.ReadCursor(ctx, s.Store.DB(), owner.AccountID, quest.Key)
	if err != nil {
		t.Fatal(err)
	}
	actor := combat.WithView(netcode.ActorState{ID: 1 << 30, ControlledBy: 7}, &combat.View{Health: 100, MaxHealth: 100})
	s.Exploration = &questEntryTestRoom{profile: owner, member: RoomObservation{ID: roomID, Mode: room.Mode,
		Owner: owner.AccountID, HasActor: true, Actor: actor}}
	call := func(ctx context.Context, action questAction, step string) error {
		t.Helper()
		body, err := json.Marshal(map[string]any{"character_id": owner.ID, "attempt": cursor.Attempt})
		if err != nil {
			return err
		}
		request := httptest.NewRequestWithContext(ctx, http.MethodPut, "/", bytes.NewReader(body))
		request.SetPathValue("room", roomID)
		request.SetPathValue("quest", quest.Key)
		request.SetPathValue("step", step)
		return s.changeRoomQuest(httptest.NewRecorder(), request, identity.Identity{Account: identity.Account{ID: owner.AccountID}}, action)
	}
	var delivered []combat.ActivityUpdate
	signal := func(_ context.Context, target, name string, payload []byte) ([]byte, error) {
		t.Helper()
		var update combat.ActivityUpdate
		if target != roomID || name != combat.ActivitySignal || json.Unmarshal(payload, &update) != nil || update.Seat != actor.ControlledBy {
			t.Fatalf("invalid quest signal to %s (%s): %s", target, name, payload)
		}
		delivered = append(delivered, update)
		return nil, nil
	}
	s.SignalRoom = signal
	if err := call(ctx, startQuestDialogue, "intro"); err != nil {
		t.Fatal(err)
	}
	request, disconnect := context.WithCancel(ctx)
	defer disconnect()
	s.SignalRoom = func(work context.Context, _, _ string, _ []byte) ([]byte, error) {
		disconnect()
		return nil, work.Err()
	}
	if err := call(request, completeQuestStep, "intro"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected disconnect during projection: %v", err)
	}
	cursors, err := quests.ReadCursors(ctx, s.Store.DB(), owner.AccountID)
	if err != nil || cursors[quest.Key].Step != "fight" {
		t.Fatalf("the saved node should already be advanced: %+v (%v)", cursors[quest.Key], err)
	}
	s.SignalRoom = signal
	if err := s.reconcileQuestRooms(ctx, []string{"unrelated-room"}); err != nil || len(delivered) != 1 {
		t.Fatalf("a host without the room attempted the signal: %v, %v", delivered, err)
	}
	rooms := []string{roomID}
	if err := s.reconcileQuestRooms(ctx, rooms); err != nil || len(delivered) != 2 ||
		delivered[1].Policy.Revision <= delivered[0].Policy.Revision || !delivered[1].Policy.GuardStage.Allows(2) {
		t.Fatalf("the host did not repair the saved guard stage: %v, %v", delivered, err)
	}
	if err := s.reconcileQuestRooms(ctx, rooms); err != nil || len(delivered) != 2 {
		t.Fatalf("an acknowledged update was resent on the same host: %v, %v", delivered, err)
	}

	// A replacement room could have loaded a checkpoint from before the
	// original host acknowledged this revision.
	replacement := NewService(s.Store, s.Configs, s.layouts, s.growth, s.templates, PlayerStart{})
	replacement.SignalRoom = signal
	pending, err := quests.PendingProjections(ctx, replacement.Store.DB(), rooms, replacement.questHost)
	if err != nil || len(pending) != 1 {
		t.Fatalf("saved room policy was unavailable to the replacement host: %v, %v", pending, err)
	}
	if err := replacement.reconcileQuestRooms(ctx, rooms); err != nil || len(delivered) != 3 ||
		delivered[2].Policy.Revision != delivered[1].Policy.Revision {
		t.Fatalf("the replacement host did not reapply the same revision: %v, %v", delivered, err)
	}
	if err := s.applyQuestRoomProjection(ctx, pending[0]); err != nil {
		t.Fatal(err)
	}
	if err := replacement.reconcileQuestRooms(ctx, rooms); err != nil || len(delivered) != 4 {
		t.Fatalf("a late acknowledgment erased the replacement host's confirmation: %v, %v", delivered, err)
	}

	s.CloseQuestRoom = func(context.Context, string, string) error { return context.DeadlineExceeded }
	if err := call(ctx, exitQuest, ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected a room closure timeout: %v", err)
	}
	if err := s.checkQuestRoomAdmission(ctx, roomID, owner.AccountID); !errors.Is(err, errQuestRoomClosing) {
		t.Fatalf("a room awaiting retirement could be reused: %v", err)
	}
	if err := s.applyQuestRoomProjection(ctx, pending[0]); err != nil {
		t.Fatal(err)
	}
	closed := 0
	s.CloseQuestRoom = func(_ context.Context, room, account string) error {
		if room != roomID || account != owner.AccountID {
			t.Fatalf("unexpected quest room retirement: %s / %s", room, account)
		}
		closed++
		return nil
	}
	if err := s.reconcileQuestRooms(ctx, rooms); err != nil || closed != 1 {
		t.Fatalf("the old generation acknowledgment hid the retirement: %d, %v", closed, err)
	}
	if err := s.reconcileQuestRooms(ctx, rooms); err != nil || closed != 1 {
		t.Fatalf("the host retried an acknowledged retirement: %d, %v", closed, err)
	}
}

func stageQuestFixture(t *testing.T) (*Service, characters.Profile, quests.Definition) {
	t.Helper()
	store := testStore(t)
	s, owner, save := progressionFixture(t, store)
	ctx := t.Context()
	finishFixtureTutorial(t, store, owner.AccountID)
	const mode = "guard-stages"
	variant := *s.layouts[save.WorldMode]
	variant.Key = mode
	variant.GuardSpawnKeys = []string{"opening-guard", "next-guard"}
	variant.Guards = variant.Guards[:2]
	s.layouts[mode] = &variant
	quest := quests.Definition{Key: "test-stages", Name: "Stage fixture", Kind: "side", RoomVariant: mode,
		Steps: []quests.Step{{Key: "intro", Mode: mode, Text: "intro", Scene: "intro", Dialogue: "intro-line", StageGuards: []string{"opening-guard"}},
			{Key: "fight", Mode: mode, Text: "defeat the next guard", Defeats: 1, StageGuards: []string{"next-guard"}},
			{Key: "end", Mode: mode, Text: "empty scene", Scene: "end", Dialogue: "end-line"}}}
	start := PlayerStart{mode: save.WorldMode, position: save.Position, quests: s.quests}
	start, err := start.WithQuests(append(quests.Clone(s.quests), quest), s.layouts)
	if err != nil {
		t.Fatal(err)
	}
	known := make(map[string]bool, len(s.layouts))
	for key := range s.layouts {
		known[key] = true
	}
	start, err = start.WithWorldPolicies(nil, s.layouts, known)
	if err != nil {
		t.Fatal(err)
	}
	s.quests, s.worldPolicies = start.quests, start.worldPolicies
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, quests.AcceptTx(ctx, tx, owner.AccountID, quest)
	}); err != nil {
		t.Fatal(err)
	}
	return s, owner, quest
}
