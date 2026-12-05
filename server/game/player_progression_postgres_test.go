package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func progressionFixture(t *testing.T, store *backend.Store) (*Service, characters.Profile, PlayerSave) {
	t.Helper()
	ctx := t.Context()
	templates, err := roles.NewTemplateCatalog([]roles.TemplateSpec{{Key: "starter", Name: "Hero", Initial: json.RawMessage(`{"level":1}`)}})
	if err != nil {
		t.Fatal(err)
	}
	layouts, err := exploration.Load("")
	if err != nil {
		t.Fatal(err)
	}
	byKey := make(map[string]*exploration.Layout, len(layouts))
	for i := range layouts {
		byKey[layouts[i].Key] = &layouts[i]
	}
	questLayout, err := byKey["skyway"].WithStartingBeacon()
	if err != nil {
		t.Fatal(err)
	}
	byKey["skyway"] = &questLayout
	start, err := NewPlayerStart(templates, "starter", *byKey["expedition"])
	if err != nil {
		t.Fatal(err)
	}
	definitions := append(quests.Clone(start.quests), quests.Definition{Key: "npc-test", Name: "NPC test", Kind: "main",
		Entry: &quests.Entry{Trigger: quests.EnterInteract, Location: &quests.EntryLocation{Mode: "expedition",
			Position: start.position, Radius: 450, Interaction: "npc-start"}},
		Steps: []quests.Step{{Key: "first", Text: "First line", Mode: "expedition", Scene: "npc", Dialogue: "first"},
			{Key: "second", Text: "Second line", Mode: "expedition", Scene: "npc", Dialogue: "second"}}},
		quests.Definition{Key: "private-test", Name: "Private test", Kind: "side", Abandonable: true, RoomVariant: "skyway",
			Steps: []quests.Step{{Key: "line", Text: "Private line", Mode: "skyway", Scene: "private", Dialogue: "line"}}})
	start, err = start.WithQuests(definitions, byKey)
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{
		Username: strings.ToLower(rand.Text()), Password: rand.Text(), DisplayName: "Pathfinder",
	}, backend.Player)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (characters.Profile, error) {
		return start.Initialize(ctx, tx, account)
	})
	if err != nil {
		t.Fatal(err)
	}
	service := NewService(store, store.Configs, byKey, DefaultGrowthRules(), templates, start)
	service.HasWorldGuests = directory.HasWorldGuestsTx
	save, err := service.playerSaveView(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	return service, profile, save
}

func finishFixtureTutorial(t *testing.T, store *backend.Store, account string) {
	t.Helper()
	ctx := t.Context()
	_, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		if _, err := tx.ExecContext(ctx, `UPDATE player_quests SET step_key='waypoint',completed=TRUE,entered=FALSE,playing=FALSE
			WHERE account_id=$1 AND quest_key='first-steps'`, account); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, quests.CloseMainRunTx(ctx, tx, account, "first-steps")
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPostgresQuestNodesAndDefeatsSurviveReentry(t *testing.T) {
	store := testStore(t)
	s, profile, save := progressionFixture(t, store)
	dialogue := quests.Definition{Key: "side-conversation", Name: "Conversation", Kind: "side",
		Steps: []quests.Step{{Key: "memory", Text: "Memory", Mode: save.WorldMode, Scene: "guide", Dialogue: "continue-line"}}}
	s.quests = append(s.quests, dialogue)
	ctx := t.Context()
	actor := combat.WithView(netcode.ActorState{ID: 1, X: save.Position.X, Z: save.Position.Z}, &combat.View{Health: 100, MaxHealth: 200})
	observation := RoomObservation{ID: "home", WorldID: save.WorldID, Mode: save.WorldMode, Personal: true, Actor: actor, HasActor: true}
	action := func(quest, step string, op questAction, expected error) {
		t.Helper()
		definition, _ := s.quests.Find(quest)
		_, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
			var interaction string
			if op == enterQuest && definition.EntryTrigger() == quests.EnterInteract {
				interaction = definition.Entry.Location.Interaction
			}
			attempt := questAttemptForTest(t, ctx, tx, profile.AccountID, quest)
			_, _, err := s.changeRoomQuestTx(ctx, tx, profile.AccountID, step, op, observation, definition, interaction, attempt)
			return struct{}{}, err
		})
		if !errors.Is(err, expected) {
			t.Fatalf("%s/%s action %d: %v, expected %v", quest, step, op, err, expected)
		}
	}
	read := func() PlayerSave {
		t.Helper()
		fresh, err := s.playerSaveView(ctx, profile.AccountID)
		if err != nil {
			t.Fatal(err)
		}
		return fresh
	}
	if _, err := s.PreparePlayerAdmission(ctx, directory.RoomView{CreateRoom: directory.CreateRoom{Mode: "arena"}}, profile, nil); !errors.Is(err, errQuestActivity) {
		t.Fatalf("unfinished tutorial permitted entering the arena: %v", err)
	}
	tutorial := save.RequiredQuest.Key
	action(tutorial, "", exitQuest, identity.ErrForbidden)
	action(tutorial, "waypoint", completeQuestStep, postgres.ErrConflict)
	action(tutorial, "opening", startQuestDialogue, nil)
	if fresh := read(); fresh.Dialogue == nil || fresh.Dialogue.Node != "arrival" {
		t.Fatalf("tutorial did not resume its open dialogue: %+v", fresh.Dialogue)
	}
	action(tutorial, "opening", completeQuestStep, nil)
	action(tutorial, "waypoint", completeQuestStep, errQuestObjective)
	goal := read().RequiredQuest.Current.Reach.Position
	observation.Actor.X, observation.Actor.Z = goal.X, goal.Z
	action(tutorial, "waypoint", completeQuestStep, nil)
	action(tutorial, "waypoint", completeQuestStep, nil)
	if fresh := read(); fresh.RequiredQuest != nil || fresh.Dialogue != nil || len(fresh.ActiveQuests) != 0 {
		t.Fatalf("tutorial completion did not enable quest-free exploration: %+v", fresh)
	}
	accept := func(key string) {
		t.Helper()
		definition, _ := s.quests.Find(key)
		_, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, quests.AcceptTx(ctx, tx, profile.AccountID, definition)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	accept("local-patrol")
	accept("npc-test")
	if fresh := read(); len(fresh.ActiveQuests) != 0 {
		t.Fatalf("accepting tasks entered them: %+v", fresh.ActiveQuests)
	}
	action("local-patrol", "", enterQuest, nil)
	accept(dialogue.Key)
	action(dialogue.Key, "", enterQuest, nil)
	action(dialogue.Key, "memory", startQuestDialogue, nil)
	if before := read().Dialogue; before == nil || before.Quest != dialogue.Key {
		t.Fatalf("missing side dialogue before starting the main quest: %+v", before)
	}
	countDefeat := func(tick netcode.Tick, occurredAt time.Time) {
		t.Helper()
		_, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, s.quests.RecordDefeatsTx(ctx, tx, exploration.GuardRewards{Room: "home", MapKey: save.WorldMode,
				Epoch: 1, Tick: tick, OccurredAt: occurredAt, Defeats: []exploration.GuardDefeat{{Contributors: []string{profile.ID}, Guard: 20}}})
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	countDefeat(1, time.Now().Add(-time.Hour))
	for tick := netcode.Tick(2); tick <= 7; tick++ {
		countDefeat(tick, time.Now())
		countDefeat(tick, time.Now())
	}
	observation.Actor.X, observation.Actor.Z = save.Position.X, save.Position.Z
	s.HasWorldGuests = func(context.Context, *sql.Tx, string, string) (bool, error) { return true, nil }
	action("npc-test", "", enterQuest, errMainQuestGuests)
	s.HasWorldGuests = directory.HasWorldGuestsTx
	action("npc-test", "", enterQuest, nil)
	action("local-patrol", "guards", completeQuestStep, errQuestActivity)
	action("npc-test", "first", startQuestDialogue, nil)
	action("npc-test", "first", completeQuestStep, nil)
	action("npc-test", "second", startQuestDialogue, nil)
	if fresh := read(); len(fresh.ActiveQuests) != 1 || fresh.MainQuest == nil || fresh.Dialogue == nil || fresh.Dialogue.Node != "second" {
		t.Fatalf("the main quest left side quests active or lost dialogue: %+v", fresh)
	}
	duringMain := time.Now().UTC()
	countDefeat(20, duringMain)
	cursors, err := quests.ReadCursors(ctx, store.DB(), profile.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	patrol, _ := s.quests.Find("local-patrol")
	view, err := s.quests.View(patrol, cursors)
	if err != nil || view.Status != "paused" || view.Count != 6 {
		t.Fatalf("the paused side quest changed or lost its progress: %+v %v", view, err)
	}
	action("npc-test", "second", completeQuestStep, nil)
	if resumed := read().Dialogue; resumed == nil || resumed.Quest != dialogue.Key || resumed.Node != "continue-line" {
		t.Fatalf("resuming the side quest lost its paused dialogue: %+v", resumed)
	}
	action(dialogue.Key, "memory", completeQuestStep, nil)
	countDefeat(21, duringMain) // Delivered after the story, but occurred during its pause.
	for tick := netcode.Tick(8); tick <= 10; tick++ {
		countDefeat(tick, time.Now())
	}
	action("local-patrol", "guards", completeQuestStep, errQuestObjective)
	countDefeat(11, time.Now())
	action("local-patrol", "guards", completeQuestStep, nil)

	private := directory.RoomView{Owner: profile.AccountID, CreateRoom: directory.CreateRoom{Mode: "skyway", Unlisted: true}}
	if _, err := s.PreparePlayerAdmission(ctx, private, profile, nil); !errors.Is(err, errQuestActivity) {
		t.Fatalf("unaccepted activity admitted into the private variant: %v", err)
	}
	accept("private-test")
	if _, err := s.PreparePlayerAdmission(ctx, private, profile, nil); err != nil {
		t.Fatal(err)
	}
	observation.Mode, observation.Personal = private.Mode, false
	action("private-test", "", exitQuest, nil)
	if fresh := read(); len(fresh.ActiveQuests) != 0 {
		t.Fatalf("leaving a variant kept its scope active: %+v", fresh)
	}
}

func TestPostgresPlayerSafeReturnPersistsDefeatedFormation(t *testing.T) {
	store := testStore(t)
	s, profile, initial := progressionFixture(t, store)
	ctx := t.Context()
	home := directory.RoomView{ID: "home", WorldID: initial.WorldID, Owner: profile.AccountID,
		CreateRoom: directory.CreateRoom{Mode: initial.WorldMode, Personal: true}}
	child := home
	child.ID, child.Mode = "child", "forest-chamber"
	checkpoint := func(room directory.RoomView, character characters.Profile, point worlds.PersonalPosition, health int32) {
		t.Helper()
		actor := combat.WithView(netcode.ActorState{ID: 1, X: point.X, Y: point.Y, Z: point.Z}, &combat.View{Health: health, MaxHealth: 200})
		_, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
			if err := worlds.WritePersonalPosition(ctx, tx, room.WorldID, character.ID, room.Mode, point); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, s.SavePlayerActor(ctx, tx, room, character, actor, true)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	read := func() PlayerSave {
		t.Helper()
		save, err := readPlayerSave(ctx, store.DB(), profile.AccountID)
		if err != nil {
			t.Fatal(err)
		}
		return save
	}
	safe := worlds.PersonalPosition{X: -2200, Z: -10200}
	last := worlds.PersonalPosition{X: -2500, Z: -13600}
	checkpoint(home, profile, safe, 83)
	checkpoint(home, profile, last, 71)
	if save := read(); save.Position != last || save.SafePosition != safe || save.Health == nil || *save.Health != 71 || save.Away {
		t.Fatalf("normal logout: %+v", save)
	}
	childPoint := worlds.PersonalPosition{X: 800, Z: 700}
	checkpoint(child, profile, childPoint, 49)
	if save := read(); save.Position != childPoint || save.ResumeMap != child.Mode || save.Away ||
		save.SafePosition != safe || save.Health == nil || *save.Health != 49 {
		t.Fatalf("owned child map lost the bookmark or its home safety anchor: %+v", save)
	}
	admissionData, err := PersonalPositionAdmission(s.templates, s.growth)(profile, &childPoint)
	if err != nil {
		t.Fatal(err)
	}
	data, err := s.restorePlayerActor(ctx, child, profile, admissionData)
	var restored combat.PlayerProfile
	if err != nil || json.Unmarshal(data, &restored) != nil || restored.Spawn == nil ||
		restored.Spawn.X != childPoint.X || restored.Spawn.Z != childPoint.Z || restored.Health == nil || *restored.Health != 49 {
		t.Fatalf("restore the child map's position and health: %s, %v", data, err)
	}
	second, err := store.CreateCharacter(ctx, profile.AccountID, "Other pilot", profile.Template, profile.Save.Data)
	if err != nil {
		t.Fatal(err)
	}
	original, err := formations.Read(ctx, store.DB(), profile.AccountID, "")
	if err != nil {
		t.Fatal(err)
	}
	finishFixtureTutorial(t, store, profile.AccountID)
	bookmark := read()
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		formation, err := formations.SaveTx(ctx, tx, profile.AccountID, formations.Preset{Name: "Other pilot", Characters: []string{second.ID}})
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, s.selectCampaignFormation(ctx, tx, profile.AccountID, formation, bookmark)
	}); err != nil {
		t.Fatal(err)
	}
	bookmark = read()
	if bookmark.ResumeMap != child.Mode || bookmark.Position != childPoint || bookmark.ResumeCharacterID != second.ID {
		t.Fatalf("changing formations wrote the child position to the wrong map: %+v", bookmark)
	}
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, s.selectCampaignFormation(ctx, tx, profile.AccountID, original, bookmark)
	}); err != nil {
		t.Fatal(err)
	}
	_, visitor, foreign := progressionFixture(t, store)
	away := child
	away.ID, away.WorldID, away.Owner = "visitor-child", foreign.WorldID, visitor.AccountID
	checkpoint(away, profile, childPoint, 49)
	if save := read(); save.Position != safe || save.ResumeMap != home.Mode || !save.Away || save.Health == nil || *save.Health != 49 {
		t.Fatalf("a visit overwrote the home return anchor: %+v", save)
	}
	data, err = s.restorePlayerActor(ctx, home, profile, []byte(`{}`))
	restored = combat.PlayerProfile{}
	if err != nil || json.Unmarshal(data, &restored) != nil || restored.Spawn == nil || restored.Spawn.X != safe.X ||
		restored.Health == nil || *restored.Health != 49 || restored.Passage != nil {
		t.Fatalf("restore safe point and HP without passage effects: %s, %v", data, err)
	}
	checkpoint(home, profile, last, 0)
	if save := read(); save.Position != last || save.Health == nil || *save.Health != 0 {
		t.Fatalf("leaving defeated must preserve the position and zero health: %+v", save)
	}
	checkpoint(home, profile, last, 200)
	if _, err := store.DB().ExecContext(ctx, `UPDATE player_formations SET second_character_id=$2 WHERE account_id=$1 AND active`,
		profile.AccountID, second.ID); err != nil {
		t.Fatal(err)
	}
	checkpoint(home, profile, last, 0)
	if save := read(); save.Health == nil || *save.Health != 0 {
		t.Fatalf("the defeated character's vitals should remain independent: %+v", save)
	}
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO player_revival_visits (world_id,account_id,map_key,point_key,visited_at)
		VALUES ($1,$2,$3,'southern-lookout',statement_timestamp())`, initial.WorldID, profile.AccountID, initial.WorldMode); err != nil {
		t.Fatal(err)
	}
	defeatedAt := worlds.PersonalPosition{X: 100, Z: 400}
	checkpoint(child, second.Profile, defeatedAt, 0)
	if save := read(); save.ResumeCharacterID != second.ID || save.Position != defeatedAt ||
		save.ResumeMap != child.Mode || save.Health == nil || *save.Health != 0 ||
		save.SafePosition != safe || save.RevivalMap != home.Mode || save.RevivalPoint != "southern-lookout" {
		t.Fatalf("a defeated player must keep the original map and beacon until confirming: %+v", save)
	}
}

func TestPostgresWorldSafetyFollowsEachVisitorAndBossExit(t *testing.T) {
	store := testStore(t)
	s, host, save := progressionFixture(t, store)
	_, guest, own := progressionFixture(t, store)
	ctx := t.Context()
	room := directory.RoomView{ID: "child", WorldID: save.WorldID, Owner: host.AccountID,
		CreateRoom: directory.CreateRoom{Mode: "forest-chamber", Personal: true}}
	checkpoint := func(profile characters.Profile, point worlds.PersonalPosition, threatened, boss, leaving bool) {
		t.Helper()
		state := combat.FormationProgress{ID: "formation", Active: profile.ID, Slots: []string{profile.ID},
			Health: map[string]int32{profile.ID: 80}, Threatened: threatened, BossEncounter: boss}
		actual, err := formations.Read(ctx, store.DB(), profile.AccountID, "")
		if err != nil {
			t.Fatal(err)
		}
		state.ID = actual.ID
		raw, _ := json.Marshal(state)
		actor := combat.WithView(netcode.ActorState{ID: 1, X: point.X, Z: point.Z, SeatData: raw},
			&combat.View{CharacterId: profile.ID, Health: 80, MaxHealth: 200})
		_, err = postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
			if err := worlds.WritePersonalPosition(ctx, tx, room.WorldID, profile.ID, room.Mode, point); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, s.SavePlayerActor(ctx, tx, room, profile, actor, leaving)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	hostPoint := worlds.PersonalPosition{X: 800, Z: 700}
	guestPoint := worlds.PersonalPosition{X: 650, Z: 650}
	checkpoint(host, hostPoint, false, false, false)
	checkpoint(guest, guestPoint, false, false, false)
	checkpoint(guest, worlds.PersonalPosition{X: 700, Z: 600}, true, false, false)
	checkpoint(host, worlds.PersonalPosition{X: 700, Z: 630}, true, true, true)
	for _, want := range []struct {
		account string
		point   worlds.PersonalPosition
	}{{host.AccountID, hostPoint}, {guest.AccountID, guestPoint}} {
		var mapKey string
		var point worlds.PersonalPosition
		err := store.DB().QueryRowContext(ctx, `SELECT map_key,x,y,z FROM player_world_safe_points WHERE world_id=$1 AND account_id=$2`,
			save.WorldID, want.account).Scan(&mapKey, &point.X, &point.Y, &point.Z)
		if err != nil || mapKey != room.Mode || point != want.point {
			t.Fatalf("unsafe location displaced the safe point for %s: %s %+v (%v)", want.account, mapKey, point, err)
		}
	}
	hostSave, err := readPlayerSave(ctx, store.DB(), host.AccountID)
	if err != nil || !hostSave.Away || hostSave.Position != hostPoint || hostSave.SafeMap != room.Mode {
		t.Fatalf("boss exit did not choose the last safe map location: %+v (%v)", hostSave, err)
	}
	guestSave, err := readPlayerSave(ctx, store.DB(), guest.AccountID)
	if err != nil || guestSave.WorldID != own.WorldID || guestSave.SafePosition != own.SafePosition {
		t.Fatalf("a visit overwrote the visitor's own safe position: %+v (%v)", guestSave, err)
	}
	mode, point, err := s.RecoverPersonalLanding(ctx, save.WorldID, host.AccountID, guest.AccountID)
	if err != nil || mode != room.Mode || point == nil || *point != guestPoint {
		t.Fatalf("host recovery ignored the guest's last safe map: %s %+v (%v)", mode, point, err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE player_world_safe_points SET x=1000000000
		WHERE world_id=$1 AND account_id=$2`, save.WorldID, guest.AccountID); err != nil {
		t.Fatal(err)
	}
	beacon, found := s.layouts[save.WorldMode].StartingBeacon()
	mode, point, err = s.RecoverPersonalLanding(ctx, save.WorldID, host.AccountID, guest.AccountID)
	if err != nil || !found || mode != save.WorldMode || point == nil || *point != worlds.PersonalPosition(beacon.SpatialPoint()) {
		t.Fatalf("an invalid guest safe point did not fall back to the world's starting beacon: %s %+v (%v)", mode, point, err)
	}
}
