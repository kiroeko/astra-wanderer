package game

import (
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
	"github.com/kiroeko/astra-wanderer/server/game/objectives"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresStableDefeatAndPassiveObjectives(t *testing.T) {
	store := testStore(t)
	s, owner, save := progressionFixture(t, store)
	_, guest, _ := progressionFixture(t, store)
	ctx := t.Context()
	finishFixtureTutorial(t, store, owner.AccountID)
	finishFixtureTutorial(t, store, guest.AccountID)
	second, err := store.CreateCharacter(ctx, owner.AccountID, "Second fighter", owner.Template, owner.Save.Data)
	if err != nil {
		t.Fatal(err)
	}
	layout := *s.layouts[save.WorldMode]
	layout.Drop = nil // Authored combat objectives must work in reward-free encounters.
	spawn, otherSpawn := layout.GuardSpawnKeys[0], layout.GuardSpawnKeys[1]
	s.layouts[layout.Key] = &layout
	side := quests.Definition{Key: "scoped-patrol", Kind: "side", Name: "Targeted patrol",
		Steps: []quests.Step{{Key: "guards", Text: "Defeat a specific guard", Mode: layout.Key, Defeats: 2, GuardSpawns: []string{spawn}}}}
	puzzle := quests.Definition{Key: "scoped-puzzle", Kind: "side", Name: "Targeted puzzle",
		Steps: []quests.Step{{Key: "mechanisms", Text: "Activate both mechanisms", Mode: layout.Key,
			WorldObjects: []string{"survey-beacon", "ruins-gate-switch"}}}}
	start := PlayerStart{mode: layout.Key, position: netcode.SpatialPosition{X: save.Position.X, Z: save.Position.Z}}
	start, err = start.WithQuests(append(quests.Clone(s.quests), side, puzzle), s.layouts)
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	reward := []assets.ItemStack{{Key: "objective-token", Quantity: 1}}
	start, err = start.WithObjectives([]objectives.Definition{
		{Key: "season-patrol", Name: "Season patrol", Kind: "battle_pass", Event: objectives.GuardDefeat, Map: layout.Key, Source: spawn, Target: 2},
		{Key: "first-defeat", Name: "First defeat", Kind: "achievement", Event: objectives.GuardDefeat, Map: layout.Key, Source: spawn, Target: 1, Reward: reward},
		{Key: "old-pass", Name: "Previous pass", Kind: "battle_pass", Event: objectives.GuardDefeat, Map: layout.Key, Source: otherSpawn, Target: 1, EndsAt: &past},
		{Key: "first-mint", Name: "First mint", Kind: "achievement", Event: objectives.Collection, Map: layout.Key, Source: "camp-mint", Target: 2, Reward: reward},
		{Key: "first-story", Name: "First story", Kind: "achievement", Event: objectives.QuestCompleted, Map: layout.Key, Source: "npc-test", Target: 1, Reward: reward},
		{Key: "opening-ruins", Name: "Opening the ruins", Kind: "achievement", Event: objectives.WorldObject, Map: layout.Key,
			Source: "ruins-gate-switch", Target: 2, Reward: reward},
	}, s.layouts)
	if err != nil {
		t.Fatal(err)
	}
	s.quests, s.objectives = start.quests, start.objectives
	commit := func(work func(*sql.Tx) error) {
		t.Helper()
		if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) { return struct{}{}, work(tx) }); err != nil {
			t.Fatal(err)
		}
	}
	commit(func(tx *sql.Tx) error {
		if err := quests.AcceptTx(ctx, tx, owner.AccountID, side); err != nil {
			return err
		}
		if err := quests.AcceptTx(ctx, tx, guest.AccountID, side); err != nil {
			return err
		}
		return quests.ParticipateTx(ctx, tx, owner.AccountID, side.Key, true)
	})
	const room, kind = "objective-room", 4
	source := directory.PersonalResultSource{World: save.WorldID, Room: room, Host: "testhost", Mode: layout.Key}
	deliver := func(tick netcode.Tick, ordinal int, when time.Time, contributors ...netcode.ActorID) {
		t.Helper()
		var message outbox.Message
		capture := PersonalExpeditionResults(source, func(_ context.Context, staged outbox.Message) error {
			message = staged
			return nil
		}, kind, combat.FirstGuardActor, &layout, false, nil)
		batch := netcode.RoomEvents{Room: room, Epoch: 1, Tick: tick, OccurredAt: when,
			Members: []netcode.RoomMember{{Actor: 1, Principal: owner.ID}, {Actor: 2, Principal: guest.ID}, {Actor: 3, Principal: second.ID}},
			Events: []netcode.WorldEvent{exploration.GuardDefeatEvent(
				netcode.WorldEvent{Kind: kind, Target: combat.FirstGuardActor + netcode.ActorID(ordinal)}, layout.Guards[ordinal], contributors[0], contributors, 1)}}
		if err := capture(ctx, batch); err != nil || message.Kind != GuardDropKind {
			t.Fatalf("defeat without a loot rule did not enter durable delivery: %q %v", message.Kind, err)
		}
		for range 2 {
			if err := s.PersistGuardDrops(ctx, message); err != nil {
				t.Fatal(err)
			}
		}
	}
	deliver(1, 1, time.Now(), 1)             // A different spawn and an expired pass.
	deliver(2, 1, past.Add(-time.Minute), 1) // A valid old result delivered after the pass ended.
	deliver(3, 0, time.Now(), 2)             // Guest accepted but did not enter the quest.
	deliver(4, 0, time.Now(), 1, 3)          // Several contributors on the same account give one count.
	member := RoomObservation{ID: room, WorldID: save.WorldID, Owner: owner.AccountID, Mode: layout.Key, Personal: true, HasActor: true,
		Actor: combat.WithView(netcode.ActorState{X: save.Position.X, Z: save.Position.Z}, &combat.View{Health: 200})}
	story, _ := s.quests.Find("npc-test")
	action := func(step string, op questAction) {
		t.Helper()
		commit(func(tx *sql.Tx) error {
			attempt := questAttemptForTest(t, ctx, tx, owner.AccountID, story.Key)
			_, _, err := s.changeRoomQuestTx(ctx, tx, owner.AccountID, step, op, member, story, "npc-start", attempt)
			return err
		})
	}
	action("", enterQuest)
	deliver(5, 0, time.Now(), 1) // The side task is paused; achievements and pass goals still run.
	action("first", startQuestDialogue)
	action("first", completeQuestStep)
	action("second", startQuestDialogue)
	action("second", completeQuestStep)
	action("second", completeQuestStep)
	mint, found := layout.CollectionNode("camp-mint")
	if !found {
		t.Fatal("missing test collection source")
	}
	for range 2 {
		commit(func(tx *sql.Tx) error {
			_, err := s.claimCollectionTx(ctx, tx, lootLocation{worldID: save.WorldID, mapKey: layout.Key}, owner, mint, 1, true, nil)
			return err
		})
	}
	commit(func(tx *sql.Tx) error {
		if err := quests.AcceptTx(ctx, tx, owner.AccountID, puzzle); err != nil {
			return err
		}
		return quests.ParticipateTx(ctx, tx, owner.AccountID, puzzle.Key, true)
	})
	worldRoom := &receiptWorld{store: store, id: save.WorldID, member: member}
	s.PersonalWorld = worldRoom
	activate := func(key string) {
		t.Helper()
		object, found := layout.WorldObject(key)
		if !found {
			t.Fatal("missing test world object")
		}
		worldRoom.member.Actor.X, worldRoom.member.Actor.Z = object.Position.X, object.Position.Z
		for range 2 {
			if _, err := s.activateWorldObject(ctx, room, identity.Identity{Account: identity.Account{ID: owner.AccountID}},
				owner.ID, key, key); err != nil {
				t.Fatal(err)
			}
		}
	}
	finishPuzzle := func(expected error) {
		t.Helper()
		_, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (quests.View, error) {
			attempt := questAttemptForTest(t, ctx, tx, owner.AccountID, puzzle.Key)
			view, _, err := s.changeRoomQuestTx(ctx, tx, owner.AccountID, "mechanisms", completeQuestStep, member, puzzle, "", attempt)
			return view, err
		})
		if !errors.Is(err, expected) {
			t.Fatalf("world-object objective returned %v, wanted %v", err, expected)
		}
	}
	activate("survey-beacon")
	finishPuzzle(errQuestObjective)
	activate("ruins-gate-switch")
	finishPuzzle(nil)
	for _, sample := range []struct {
		account string
		count   int
	}{{owner.AccountID, 1}, {guest.AccountID, 0}} {
		cursors, err := quests.ReadCursors(ctx, store.DB(), sample.account)
		if err != nil || cursors[side.Key].Count != sample.count {
			t.Fatalf("incorrect target, entry, replay or pause credit: %v instead of %d (%v)", cursors[side.Key], sample.count, err)
		}
	}
	api, err := backend.NewAPI(store, &backend.Rooms{}, backend.APIOptions{Templates: s.templates.Public()})
	if err != nil {
		t.Fatal(err)
	}
	s.objectives.RegisterRoutes(api.Protect, store.DB(), s.readObjectiveState)
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/player-save/objectives", nil)
	request.Header.Set("Authorization", "Bearer "+fixtureGameSession(t, store, owner.AccountID).AccessToken)
	response := httptest.NewRecorder()
	api.ServeHTTP(response, request)
	want := map[string]int{"first-defeat": 1, "first-mint": 1, "first-story": 1, "old-pass": 1, "opening-ruins": 1, "season-patrol": 2}
	var views []objectives.View
	if err := json.Unmarshal(response.Body.Bytes(), &views); response.Code != http.StatusOK || err != nil || len(views) != len(want) {
		t.Fatalf("incomplete passive progress: HTTP %d %s (%v)", response.Code, response.Body, err)
	}
	for _, view := range views {
		unfinished := view.Key == "first-mint" || view.Key == "opening-ruins"
		if view.Count != want[view.Key] || (view.CompletedAt == nil) != unfinished {
			t.Fatalf("incorrect progress for %s: %+v", view.Key, view)
		}
	}
	var drops int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM exploration_drops WHERE world_id=$1`, save.WorldID).Scan(&drops); err != nil || drops != 0 {
		t.Fatalf("the reward-free objective created %d drops (%v)", drops, err)
	}
	archive, err := store.ExportAccount(ctx, owner.AccountID, ExportAccountData)
	if err != nil {
		t.Fatal(err)
	}
	var data accountGameExport
	if err := json.Unmarshal(archive.GameData, &data); err != nil || data.PlayerSave == nil ||
		len(data.PlayerSave.Objectives) != len(want)-2 || len(data.PlayerSave.Statistics) == 0 {
		t.Fatalf("archive lost passive objective progress and statistics: %v", err)
	}
}
