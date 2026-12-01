package game

import (
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresQuestGuardStageFollowsPersistedNodeAndFiltersDefeats(t *testing.T) {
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
	quest := QuestDefinition{Key: "test-stages", Name: "Stage fixture", Kind: "side", RoomVariant: mode,
		Steps: []QuestStep{{Key: "intro", Mode: mode, Text: "intro", Scene: "intro", Dialogue: "intro-line", StageGuards: []string{"opening-guard"}},
			{Key: "fight", Mode: mode, Text: "defeat the next guard", Defeats: 1, StageGuards: []string{"next-guard"}},
			{Key: "end", Mode: mode, Text: "empty scene", Scene: "end", Dialogue: "end-line"}}}
	start := PlayerStart{mode: save.WorldMode, position: save.Position, quests: s.quests}
	start, err := start.WithQuests(append(cloneQuests(s.quests), quest), s.layouts)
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
	transact := func(apply func(*sql.Tx) error) {
		t.Helper()
		if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) { return struct{}{}, apply(tx) }); err != nil {
			t.Fatal(err)
		}
	}
	transact(func(tx *sql.Tx) error { return acceptQuest(ctx, tx, owner.AccountID, quest) })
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
			_, policy, err = s.changeRoomQuestTx(ctx, tx, owner.AccountID, step, command, observation, quest, "")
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
	cursors, err := readQuestCursors(ctx, store.DB(), owner.AccountID)
	if err != nil || cursors[quest.Key].Count != 0 {
		t.Fatalf("a guard from the prior stage credited the new objective: %+v (%v)", cursors[quest.Key], err)
	}
	defeat(combat.FirstGuardActor+1, "next-guard")
	end := action("fight", completeQuestStep)
	if end.Revision <= fight.Revision || end.GuardStage == nil || len(end.GuardStage.Enabled) != 0 {
		t.Fatalf("the last scene did not hide all stage guards: %+v", end)
	}
}
