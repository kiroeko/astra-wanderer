package game

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/home"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/scene"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func TestPostgresPersistentWorldScopesRoundTrip(t *testing.T) {
	store := testStore(t)
	s, profile, initial := progressionFixture(t, store)
	ctx, account := t.Context(), profile.AccountID
	const island, islandHome, dream = "fixture-island", "fixture-island-home", "fixture-dream"
	gate := exploration.WorldObject{Key: "shore-gate", QuestOnly: true, OpensDoor: &exploration.Rect{}}
	s.layouts[island] = &exploration.Layout{Key: island, Camp: exploration.Point{X: 2000, Z: 1000}, WorldObjects: []exploration.WorldObject{gate}}
	s.layouts[islandHome] = &exploration.Layout{Key: islandHome, Home: true}
	s.layouts[dream] = &exploration.Layout{Key: dream, WorldObjects: []exploration.WorldObject{{Key: "dream-gate"}}}
	quest := quests.Definition{Key: "world-scope", Name: "Dream passage", Kind: "main", RoomVariant: dream, Abandonable: true,
		Entry: &quests.Entry{Trigger: quests.EnterInteract, Location: &quests.EntryLocation{Mode: initial.WorldMode,
			Position: netcode.SpatialPosition{X: initial.Position.X, Z: initial.Position.Z}, Radius: 200, Interaction: "dream-guide"}},
		Steps:        []quests.Step{{Key: "farewell", Text: "Farewell", Mode: dream, Scene: "dream", Dialogue: "farewell"}},
		UnlockWorlds: []string{island}, UnlockGates: []quests.GateUnlock{{World: island, Map: island, Gate: gate.Key}}}
	start := PlayerStart{mode: initial.WorldMode, quests: append(s.quests, quest)}
	knownModes := make(map[string]bool, len(s.layouts))
	for key := range s.layouts {
		knownModes[key] = true
	}
	start, err := start.WithWorldPolicies(map[string]WorldPolicy{
		island: {RecordChanges: true, Lifetime: WorldPermanent}, dream: {RecordChanges: true, Lifetime: WorldTemporary},
	}, s.layouts, knownModes)
	if err != nil {
		t.Fatal(err)
	}
	s.quests, s.worldPolicies = start.quests, start.worldPolicies
	transact := func(run func(*sql.Tx) error) {
		t.Helper()
		if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) { return struct{}{}, run(tx) }); err != nil {
			t.Fatal(err)
		}
	}
	finishFixtureTutorial(t, store, account)
	transact(func(tx *sql.Tx) error { return quests.AcceptTx(ctx, tx, account, quest) })
	if _, err := worlds.ReadOwned(ctx, store.DB(), account, island, true); !postgres.IsMissing(err) {
		t.Fatalf("new world was available before its quest: %v", err)
	}
	attempt := questAttemptForTest(t, ctx, store.DB(), account, quest.Key)
	if _, err := s.prepareQuestVariant(ctx, account, quest.Key, attempt, false); !errors.Is(err, quests.ErrEntry) {
		t.Fatalf("opened the variant before its main-world interaction: %v", err)
	}
	transact(func(tx *sql.Tx) error {
		member := RoomObservation{WorldID: initial.WorldID, Owner: account, Mode: initial.WorldMode, Personal: true,
			Actor: combat.WithView(netcode.ActorState{X: initial.Position.X, Z: initial.Position.Z}, &combat.View{Health: 200}), HasActor: true}
		_, _, err := s.changeRoomQuestTx(ctx, tx, account, "", enterQuest, member, quest, "dream-guide", attempt)
		return err
	})
	cursors, err := s.prepareQuestVariant(ctx, account, quest.Key, questAttemptForTest(t, ctx, store.DB(), account, quest.Key), false)
	if err != nil || cursors[quest.Key].WorldID == "" || !cursors[quest.Key].Entered || !cursors[quest.Key].EntryAuthorized {
		t.Fatalf("opening an instance lost the authorized main quest entry: %v, %v", cursors, err)
	}
	dreamID := cursors[quest.Key].WorldID
	transact(func(tx *sql.Tx) error {
		state, err := worlds.LockPersonalTx(ctx, tx, dreamID)
		if err != nil {
			return err
		}
		_, _, err = exploration.RecordMechanismTx(ctx, tx, state, dream, "dream-gate")
		if err != nil {
			return err
		}
		_, err = worlds.SaveTx(ctx, tx, state, state.Data)
		return err
	})
	dreamRoom := directory.RoomView{ID: "dream-run", WorldID: dreamID, Owner: account,
		CreateRoom: directory.CreateRoom{Mode: dream, Personal: true, Unlisted: true}}
	actor := combat.WithView(netcode.ActorState{ID: 1, X: 20, Z: 10}, &combat.View{Health: 120, MaxHealth: 200})
	if _, err := s.PreparePlayerAdmission(ctx, dreamRoom, profile, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	transact(func(tx *sql.Tx) error { return s.SavePlayerActor(ctx, tx, dreamRoom, profile, actor, true) })
	reopened, err := s.prepareQuestVariant(ctx, account, quest.Key, cursors[quest.Key].Attempt, true)
	saved, loadErr := worlds.ReadPersonal(ctx, store.DB(), dreamID)
	active, stateErr := exploration.ReadOpenMechanisms(ctx, store.DB(), dreamID, dream)
	if err != nil || loadErr != nil || stateErr != nil || reopened[quest.Key].WorldID != dreamID || !active["dream-gate"] {
		t.Fatalf("room shutdown reset a live quest world: %v %v %v %+v", err, loadErr, stateErr, active)
	}
	observation := RoomObservation{ID: dreamRoom.ID, WorldID: dreamID, Mode: dream, Personal: true, Actor: actor, HasActor: true}
	advance := func(action questAction) {
		t.Helper()
		transact(func(tx *sql.Tx) error {
			_, _, err := s.changeRoomQuestTx(ctx, tx, account, "farewell", action, observation, quest, "", cursors[quest.Key].Attempt)
			return err
		})
	}
	advance(startQuestDialogue)
	archive, err := store.ExportAccount(ctx, account, ExportAccountData)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := start.PrepareAccountImportData(archive.GameData, []string{profile.ID})
	if err != nil || plan.Apply == nil {
		t.Fatalf("could not prepare an archive with a quest world: %v", err)
	}
	copyAccount, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()),
		DisplayName: "Imported explorer", Password: rand.Text()}, backend.Player)
	if err != nil {
		t.Fatal(err)
	}
	copyHero, err := store.CreateCharacter(ctx, copyAccount.ID, "Imported explorer", profile.Template, profile.Save.Data)
	if err != nil {
		t.Fatal(err)
	}
	importArchive := func() {
		t.Helper()
		transact(func(tx *sql.Tx) error {
			return plan.Apply(ctx, tx, copyAccount.ID, map[string]string{profile.ID: copyHero.ID})
		})
	}
	importArchive()
	imported, err := quests.ReadCursors(ctx, store.DB(), copyAccount.ID)
	copyWorld, copyErr := worlds.ReadPersonal(ctx, store.DB(), imported[quest.Key].WorldID)
	copiedMechanisms, mechanismErr := exploration.ReadOpenMechanisms(ctx, store.DB(), copyWorld.ID, dream)
	if err != nil || copyErr != nil || mechanismErr != nil || !copiedMechanisms["dream-gate"] ||
		copyWorld.ID == dreamID || string(copyWorld.Data) != string(saved.Data) || !imported[quest.Key].Playing {
		t.Fatalf("import lost the cursor or used another player's quest world: %v %v %+v", err, copyErr, imported)
	}
	var visitsOpen bool
	if err := store.DB().QueryRowContext(ctx, `SELECT w.visits_open FROM player_main_quest_runs q JOIN world_states w ON w.id=q.world_id
		WHERE q.account_id=$1 AND q.ended_at IS NULL`, copyAccount.ID).Scan(&visitsOpen); err != nil || visitsOpen {
		t.Fatalf("the imported active story did not keep visits suspended: %t, %v", visitsOpen, err)
	}
	advance(exitQuest)
	if _, err := worlds.ReadPersonal(ctx, store.DB(), dreamID); !postgres.IsMissing(err) {
		t.Fatalf("explicit exit did not retire the quest world: %v", err)
	}
	if err := worlds.DeleteRetiredTemporary(ctx, store.DB(), dreamID); err != nil {
		t.Fatal(err)
	}
	attempt = questAttemptForTest(t, ctx, store.DB(), account, quest.Key)
	transact(func(tx *sql.Tx) error {
		member := RoomObservation{WorldID: initial.WorldID, Owner: account, Mode: initial.WorldMode, Personal: true, HasActor: true,
			Actor: combat.WithView(netcode.ActorState{X: initial.Position.X, Z: initial.Position.Z}, &combat.View{Health: 200})}
		_, _, err := s.changeRoomQuestTx(ctx, tx, account, "", enterQuest, member, quest, "dream-guide", attempt)
		return err
	})
	cursors, err = s.prepareQuestVariant(ctx, account, quest.Key, attempt, false)
	if err != nil || cursors[quest.Key].WorldID == dreamID {
		t.Fatalf("new attempt did not acquire its own world: %+v (%v)", cursors, err)
	}
	dreamID = cursors[quest.Key].WorldID
	observation.WorldID = dreamID
	if fresh, err := exploration.ReadOpenMechanisms(ctx, store.DB(), dreamID, dream); err != nil || fresh["dream-gate"] {
		t.Fatalf("new attempt inherited a former scene change: %+v (%v)", fresh, err)
	}
	advance(startQuestDialogue)
	advance(completeQuestStep)
	advance(completeQuestStep)
	if _, err := worlds.ReadPersonal(ctx, store.DB(), dreamID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("completed quest still allowed reads of its prior instance: %v", err)
	}
	unlocked, err := worlds.ReadOwned(ctx, store.DB(), account, island, true)
	permanentGates, gateErr := exploration.ReadOpenMechanisms(ctx, store.DB(), unlocked.ID, island)
	if err != nil || gateErr != nil || unlocked.Revision != 2 || !permanentGates[gate.Key] {
		t.Fatalf("permanent world and gate did not unlock exactly once: %+v, %v / %v", unlocked, err, gateErr)
	}
	retired, err := worlds.RetiredTemporaryIDs(ctx, store.DB(), []string{dream}, 1)
	if err != nil || len(retired) != 1 || retired[0] != dreamID {
		t.Fatalf("hosts for this quest mode could not find the retired world: %v, %v", retired, err)
	}
	if err := worlds.DeleteRetiredTemporary(ctx, store.DB(), dreamID); err != nil {
		t.Fatal(err)
	}
	safe := worlds.PersonalPosition{X: 2100, Z: 1150}
	homePosition := worlds.PersonalPosition{X: 620, Z: 430}
	var homeID string
	visit := rand.Text()
	transact(func(tx *sql.Tx) error {
		if err := worlds.WritePersonalPosition(ctx, tx, unlocked.ID, profile.ID, island, safe); err != nil {
			return err
		}
		if err := scene.WriteSafePointTx(ctx, tx, unlocked.ID, account, island, safe); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO exploration_collection_states (world_id,map_key,node_key,generation,available_at)
			VALUES ($1,$2,'shore-chest',1,NULL), ($1,$2,'shore-mint',2,statement_timestamp()+interval '5 minute')`, unlocked.ID, island); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO exploration_guard_refreshes (world_id,map_key,spawn_key,defeated_at,ready_at)
			VALUES ($1,$2,'shore-guard',statement_timestamp(),statement_timestamp()+interval '5 minute')`, unlocked.ID, island); err != nil {
			return err
		}
		home, err := home.OpenWorldTx(ctx, tx, account, islandHome)
		if err != nil {
			return err
		}
		homeID = home.ID
		if err := worlds.WritePersonalPosition(ctx, tx, homeID, profile.ID, islandHome, homePosition); err != nil {
			return err
		}
		if _, err := admission.SetMapVisitPolicyTx(ctx, tx, homeID, account, islandHome, worlds.FriendsMayVisit); err != nil {
			return err
		}
		if _, err := admission.SetVisitPolicyTx(ctx, tx, unlocked.ID, account, worlds.FriendsMayVisit); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO personal_world_memberships
			(character_id,world_id,session_id,token,visit_map,room_id,host_id,host_incarnation,recover_until)
			VALUES ($1,$2,'fixture-session',$3,$4,'departed-room','departed-host','one',statement_timestamp()+interval '30 seconds')`,
			copyHero.ID, homeID, visit, islandHome); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO home_furniture(world_id,map_key,id,item_key,x,z,heading,visit_handle)
			VALUES ($1,$2,'house-chair','chair',500,600,45,NULL), ($1,$2,'guest-chair','chair',700,600,0,$3)`,
			homeID, islandHome, visit); err != nil {
			return err
		}
		return writePlayerSave(ctx, tx, account, PlayerSave{WorldID: unlocked.ID, ProtagonistID: profile.ID, ResumeCharacterID: profile.ID, ResumeMap: island})
	})
	archive, err = store.ExportAccount(ctx, account, ExportAccountData)
	if err != nil {
		t.Fatal(err)
	}
	plan, err = start.PrepareAccountImportData(archive.GameData, []string{profile.ID})
	if err != nil || plan.Apply == nil {
		t.Fatalf("could not prepare the archive with two main worlds and Home: %v", err)
	}
	importArchive()
	loaded, err := readPlayerSave(ctx, store.DB(), copyAccount.ID)
	copiedGates, copiedGateErr := exploration.ReadOpenMechanisms(ctx, store.DB(), loaded.WorldID, island)
	var roots, collections, cooldowns int
	countErr := store.DB().QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM player_main_worlds h JOIN world_states w ON w.id=h.world_id WHERE w.owner_id=$1),
		(SELECT count(*) FROM exploration_collection_states WHERE world_id=$2 AND
			(node_key='shore-chest' AND generation=1 AND available_at IS NULL OR
			node_key='shore-mint' AND generation=2 AND available_at > statement_timestamp())),
		(SELECT count(*) FROM exploration_guard_refreshes WHERE world_id=$2 AND spawn_key='shore-guard'
			AND ready_at > statement_timestamp())`, copyAccount.ID, loaded.WorldID).Scan(&roots, &collections, &cooldowns)
	if err != nil || countErr != nil || copiedGateErr != nil || !copiedGates[gate.Key] || loaded.WorldMode != island || loaded.ResumeMap != island ||
		loaded.WorldID == unlocked.ID || loaded.Position != safe || roots != 2 || collections != 2 || cooldowns != 1 {
		t.Fatalf("restored save lost a world or its resource state: %+v (%d worlds, %d collections, %d cooldowns) %v / %v",
			loaded, roots, collections, cooldowns, err, errors.Join(countErr, copiedGateErr))
	}
	var copiedHome string
	var copiedHomePosition worlds.PersonalPosition
	if err := store.DB().QueryRowContext(ctx, `SELECT h.world_id,p.x,p.y,p.z FROM player_home_worlds h
		JOIN world_states w ON w.id=h.world_id JOIN personal_world_positions p ON p.world_id=w.id
		WHERE w.owner_id=$1 AND w.mode_key=$2 AND p.character_id=$3`, copyAccount.ID, islandHome, copyHero.ID).
		Scan(&copiedHome, &copiedHomePosition.X, &copiedHomePosition.Y, &copiedHomePosition.Z); err != nil ||
		copiedHome == homeID || copiedHome == loaded.WorldID || copiedHomePosition != homePosition {
		t.Fatalf("restored Home lost its independent ID or position: %s %+v (%v)", copiedHome, copiedHomePosition, err)
	}
	mode, err := worlds.ReadMapVisitPolicy(ctx, store.DB(), copiedHome, islandHome)
	var worldPolicy worlds.VisitPolicy
	if err := store.DB().QueryRowContext(ctx, `SELECT visit_policy FROM world_states WHERE id=$1`, loaded.WorldID).
		Scan(&worldPolicy); err != nil || worldPolicy != worlds.FriendsMayVisit {
		t.Fatalf("restored world lost its direct friend policy: %v (%v)", worldPolicy, err)
	}
	var furniture int
	copiedErr := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM home_furniture WHERE world_id=$1 AND map_key=$2
		AND id='house-chair' AND item_key='chair' AND (x,z,heading)=(500,600,45) AND visit_handle IS NULL`,
		copiedHome, islandHome).Scan(&furniture)
	if err != nil || copiedErr != nil || mode != worlds.FriendsMayVisit || furniture != 1 {
		t.Fatalf("archive lost the home preference or owner's furniture: %s %d (%v, %v)", mode, furniture, err, copiedErr)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM home_furniture WHERE world_id=$1`, copiedHome).Scan(&furniture); err != nil || furniture != 1 {
		t.Fatalf("the house archive copied a visitor's furniture: %d (%v)", furniture, err)
	}
	repository := directory.New(store.DB())
	holder := func(want sql.NullString) {
		t.Helper()
		var got sql.NullString
		if err := store.DB().QueryRowContext(ctx, `SELECT visit_handle FROM home_furniture WHERE world_id=$1
			AND map_key=$2 AND id='guest-chair'`, homeID, islandHome).Scan(&got); err != nil || got != want {
			t.Fatalf("furniture guest handle = %+v, want %+v (%v)", got, want, err)
		}
	}
	if err := repository.EndExpiredVisits(ctx); err != nil {
		t.Fatal(err)
	}
	holder(sql.NullString{String: visit, Valid: true})
	if _, err := store.DB().ExecContext(ctx, `UPDATE personal_world_memberships SET recover_until=statement_timestamp()-interval '1 second'
		WHERE character_id=$1`, copyHero.ID); err != nil {
		t.Fatal(err)
	}
	if err := repository.EndExpiredVisits(ctx); err != nil {
		t.Fatal(err)
	}
	holder(sql.NullString{})
}
