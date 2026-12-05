//go:build windows && amd64

package native

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/objectives"
	"github.com/kiroeko/astra-wanderer/server/game/progression"
	gamequests "github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/scene"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func TestPostgresSpatialDungeonEntryAndClear(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined C++ and GNS bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	store, work, bin, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 0, false)
	layouts, err := exploration.Load("")
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(layouts, func(layout exploration.Layout) bool { return layout.Key == "skyway" })
	if index < 0 {
		t.Fatal("missing Skyway layout")
	}
	upper := spatial.Point{X: -400, Y: 4_000}
	lower := spatial.Point{X: upper.X}
	sourceLayout := layouts[index]
	sourceLayout.Key = "skyway-haven"
	trial := sourceLayout
	trial.Key = "skyway-dungeon"
	definition := *sourceLayout.Spatial
	definition.Camp = upper
	definition.Simulation.Regions = slices.Clone(definition.Simulation.Regions)
	upperRegion := &definition.Simulation.Regions[1]
	upperRegion.Guards = slices.Clone(upperRegion.Guards)
	upperRegion.Guards[0].Key = "bridge-warden"
	trial.Spatial = &definition
	puzzle := trial
	puzzle.Key = "skyway-puzzle"
	puzzle.ForbidCharacterSwitch = true
	questMap := trial
	questMap.Key = "skyway-quest"
	questMap.RevivalPoints = []exploration.RevivalPoint{{Key: "quest-entry", Position: exploration.Point{X: upper.X, Z: upper.Z},
		Height: upper.Y, Radius: 150, Automatic: true}}
	dialogueMap := trial
	dialogueMap.Key = "skyway-scene"
	dialogueMap.RevivalPoints = questMap.RevivalPoints
	layouts = append(layouts, sourceLayout, trial, puzzle, questMap, dialogueMap)
	rawMaps, err := json.Marshal(map[string]any{"format_version": 1, "maps": layouts})
	if err != nil {
		t.Fatal(err)
	}
	mapFile := filepath.Join(work, "dungeon-spatial-maps.json")
	if err := os.WriteFile(mapFile, rawMaps, 0o600); err != nil {
		t.Fatal(err)
	}
	health, damage, off := int32(20), int32(0), false
	reward := &dungeons.Reward{Delivery: dungeons.RewardStation, Point: &dungeons.RewardPoint{Position: upper, Radius: 800},
		Grant: dungeons.Assets{Item: assets.ItemStack{Key: "skyway-medal", Quantity: 1}}}
	questRewards := []assets.ItemStack{{Key: "bridge-quest-keepsake", Quantity: 1}}
	const questKey = "bridge-quest"
	const dialogueQuest = "bridge-dialogue"
	const questPass = "bridge-quest-pass"
	returnPoint := netcode.SpatialPosition{X: -1500, Z: -10800}
	quests := []gamequests.Definition{
		{Key: "first-steps", Name: "Tutorial", Kind: "main", AutoAccept: true, Required: true,
			Area: &gamequests.Area{Mode: "expedition", Bounds: combat.ActivityBounds{
				Min: exploration.Point{X: -2000, Z: -11000}, Max: exploration.Point{X: -1000, Z: -10000}}},
			CompletionReturn: &scene.Landing{Mode: "expedition", Position: returnPoint},
			Steps:            []gamequests.Step{{Key: "waypoint", Text: "Arrive", Mode: "expedition", Scene: "arrival", Dialogue: "greeting"}}},
		{Key: questKey, Name: "The upper bridge", Kind: "main", RoomVariant: questMap.Key,
			Entry: &gamequests.Entry{Trigger: "interact", Location: &gamequests.EntryLocation{Mode: "expedition",
				Interaction: "start-bridge", Position: netcode.SpatialPosition{X: -1500, Z: -10600}, Radius: 800}},
			CompletionReturn: &scene.Landing{Mode: "expedition", Position: returnPoint},
			Reward:           &gamequests.Reward{Items: questRewards},
			Area: &gamequests.Area{Mode: questMap.Key, Bounds: combat.ActivityBounds{
				Min: combat.SpawnPosition{X: -2000, Z: -1000}, Max: combat.SpawnPosition{X: 1000, Z: 1000}, MinY: 3500, MaxY: 4500}},
			Dungeon: &dungeons.Rule{TimeLimitSeconds: 4,
				Interactions: []exploration.DungeonInteraction{{Key: "bridge", Position: upper, Radius: 800}}},
			Steps: []gamequests.Step{
				{Key: "meet", Text: "Meet by camp", Mode: "expedition", Reach: &gamequests.Reach{Position: spatial.Point{X: -1500, Z: -10600}, Radius: 800}},
				{Key: "solve", Text: "Inspect the upper bridge", Mode: questMap.Key, DungeonClear: true,
					RequiredItems: []gamequests.StepItem{{Key: questPass, Quantity: 1, Consume: true}}},
			}},
		{Key: dialogueQuest, Name: "Bridge memories", Kind: "side", RoomVariant: dialogueMap.Key,
			Steps: []gamequests.Step{{Key: "memory", Text: "Listen", Mode: dialogueMap.Key, Scene: "bridge", Dialogue: "memory-start"}}},
	}
	settings, err := json.Marshal(map[string]any{"format_version": 1, "database": map[string]string{"dsn": dsn},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true, "dll": dll,
			"cluster_key": rand.Text() + rand.Text(), "exploration_config": mapFile, "effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": map[string]any{"enabled_modes": []string{"expedition", "forest-chamber", sourceLayout.Key, trial.Key, puzzle.Key, questMap.Key, dialogueMap.Key},
			"quests": quests,
			"worlds": map[string]game.WorldPolicy{
				sourceLayout.Key: {Lifetime: game.WorldPermanent}, dialogueMap.Key: {Lifetime: game.WorldTemporary, RecordChanges: true},
			},
			"objectives": []objectives.Definition{
				{Key: "warden-guard", Name: "Bridge warden", Kind: "achievement", Event: "guard_defeat",
					Map: trial.Key, Source: "bridge-warden", Target: 1, Reward: []assets.ItemStack{{Key: "warden-achievement", Quantity: 1}}},
				{Key: "warden-clear", Name: "Bridge trial", Kind: "achievement", Event: "dungeon_clear",
					Map: trial.Key, Target: 1, Reward: []assets.ItemStack{{Key: "bridge-achievement", Quantity: 1}}},
			},
			"activities": map[string]game.ActivityRule{
				trial.Key: {Solo: true, Multiplayer: true, Players: 2, Dungeon: &dungeons.Rule{
					Entrances: []dungeons.Entrance{{Key: "bridge", Map: sourceLayout.Key, Position: upper, Radius: 800}},
					Guards:    []string{"bridge-warden"}, Reward: reward,
					GuardProfiles: map[string]combat.FighterAttributes{"bridge-warden": {MaxHealth: &health, Damage: &damage}},
					Lineup: &dungeons.Lineup{Slots: 1, LockedSlots: []string{"cloud-trial"}, Trials: []dungeons.Trial{
						{Key: "cloud-trial", Template: "vanguard", Profile: json.RawMessage(`{"attributes":{"max_health":123,"attack_damage":17}}`)},
					}},
				}},
				puzzle.Key: {Solo: true, Dungeon: &dungeons.Rule{StreamMap: true, Reward: reward,
					Lineup: &dungeons.Lineup{Slots: 2, LockedSlots: []string{"", "puzzle-trial"}, Trials: []dungeons.Trial{
						{Key: "puzzle-trial", Template: "vanguard", Profile: json.RawMessage(`{"attributes":{"max_health":123}}`)},
					}},
					Mechanisms: []exploration.DungeonMechanism{
						{DungeonInteraction: exploration.DungeonInteraction{Key: "bridge", Position: upper, Radius: 800, SwitchToSlot: 2}},
						{DungeonInteraction: exploration.DungeonInteraction{Key: "floor", Position: lower, Radius: 800},
							StartsActive: true, TargetActive: &off},
					},
				}},
			}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, settings, 0o600); err != nil {
		t.Fatal(err)
	}
	origin, _ := startProductionRecoveryHost(t, ctx, bin, config, work, rand.Text())
	fixture := dungeonRewardFixture{ctx: ctx, origin: origin, store: store}
	client := testSockets(t)
	t.Run("tutorial_landing", func(t *testing.T) {
		username, password := strings.ToLower(rand.Text()), rand.Text()
		fixture.call(t, http.MethodPost, "/v1/accounts", "", map[string]string{
			"username": username, "password": password, "display_name": "Tutorial pilot",
		}, nil, http.StatusCreated)
		var session backend.Session
		fixture.call(t, http.MethodPost, "/v1/sessions", "", map[string]string{"username": username, "password": password}, &session, http.StatusCreated)
		var save game.PlayerSave
		fixture.call(t, http.MethodGet, "/v1/player-save", session.AccessToken, nil, &save, http.StatusOK)
		var entry struct{ Grant admission.Grant }
		fixture.call(t, http.MethodPost, "/v1/player-save/continue", session.AccessToken, struct{}{}, &entry, http.StatusOK)
		link, _, welcome := joinCampaignFixture(t, ctx, client, entry.Grant, nil)
		before := controlledFixtureActor(welcome.Baseline)
		base := "/v1/rooms/" + entry.Grant.Room.ID + "/quests/first-steps/steps/waypoint/"
		input := map[string]any{"character_id": save.ProtagonistID, "attempt": save.RequiredQuest.Attempt}
		fixture.call(t, http.MethodPut, base+"dialogue", session.AccessToken, input, nil, http.StatusOK)
		fixture.call(t, http.MethodPut, base+"complete", session.AccessToken, input, nil, http.StatusOK)
		waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
			actor := controlledFixtureActor(packet.GetSnapshot())
			return actor != nil && actor.GetX() == returnPoint.X && actor.GetZ() == returnPoint.Z && actor.MotionRevision > before.MotionRevision
		})
		fixture.call(t, http.MethodDelete, "/v1/personal-worlds/"+save.WorldID+"/presence/"+save.ProtagonistID, session.AccessToken, nil, nil, http.StatusNoContent)
		link.Close()
		fixture.call(t, http.MethodPost, "/v1/player-save/continue", session.AccessToken, struct{}{}, &entry, http.StatusOK)
		_, _, back := joinCampaignFixture(t, ctx, client, entry.Grant, nil)
		if actor := controlledFixtureActor(back.Baseline); actor.GetX() != returnPoint.X || actor.GetZ() != returnPoint.Z {
			t.Fatalf("tutorial landing did not survive re-entry: %+v", actor)
		}
	})
	t.Run("linked_combat", func(t *testing.T) {
		owner, guest := fixture.createPilot(t), fixture.createPilot(t)
		giveFixtureVisitAccess(t, ctx, store, progression.DefaultRules().ExperienceThresholds[4], owner.session.ID, guest.session.ID)
		world, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (worlds.Snapshot, error) {
			world, err := worlds.OpenTx(ctx, tx, owner.session.ID, sourceLayout.Key, true, []byte("{}"))
			if err != nil {
				return worlds.Snapshot{}, err
			}
			spawn := sourceLayout.Spatial.Camp
			_, err = tx.ExecContext(ctx, "INSERT INTO player_main_worlds (world_id) VALUES ($1)", world.ID)
			if err == nil {
				_, err = tx.ExecContext(ctx, `INSERT INTO player_world_safe_points (world_id,account_id,map_key,x,y,z)
					VALUES ($1,$2,$3,$4,$5,$6)`, world.ID, owner.session.ID, sourceLayout.Key, spawn.X, spawn.Y, spawn.Z)
			}
			return world, err
		})
		if err != nil {
			t.Fatal(err)
		}
		ownerInput := map[string]string{"character_id": owner.character}
		guestInput := map[string]string{"character_id": guest.character}
		var grant admission.Grant
		fixture.call(t, http.MethodPost, "/v1/player-save/worlds/"+world.ID+"/enter", owner.session.AccessToken,
			ownerInput, &grant, http.StatusOK)
		ownerLink, ownerConn, ownerWelcome := joinCampaignFixture(t, ctx, client, grant, nil)
		awaitRecovery(t, ctx, func() bool {
			var save game.PlayerSave
			fixture.call(t, http.MethodGet, "/v1/player-save", owner.session.AccessToken, nil, &save, http.StatusOK)
			return save.WorldID == world.ID
		})
		var guestDeparture gameEntry
		fixture.call(t, http.MethodPost, "/v1/player-save/continue", guest.session.AccessToken, struct{}{}, &guestDeparture, http.StatusOK)
		joinCampaignFixture(t, ctx, client, guestDeparture.Grant, nil)
		waitForEnteredVisitSeat(t, ctx, store.DB(), guest.character, guestDeparture.Grant.Room.ID)
		fixture.call(t, http.MethodPost, "/v1/player-save/world-visits/"+owner.session.ID, guest.session.AccessToken, struct{}{}, nil, http.StatusNoContent)
		fixture.call(t, http.MethodPut, "/v1/personal-worlds/"+world.ID+"/visit-requests/"+guest.session.ID,
			owner.session.AccessToken, map[string]bool{"allow": true}, nil, http.StatusNoContent)
		var visitor admission.Grant
		awaitRecovery(t, ctx, func() bool {
			status, err := fixture.request(http.MethodGet, "/v1/player-save/world-visits/current", guest.session.AccessToken, nil, &visitor)
			return status == http.StatusOK && err == nil
		})
		guestLink, guestConn, guestWelcome := joinCampaignFixture(t, ctx, client, visitor, nil)
		moveDungeonSpatial(t, ctx, ownerLink, ownerConn, ownerWelcome, 1, lower)
		parties := "/v1/rooms/" + grant.Room.ID + "/dungeon-parties"
		invite := map[string]any{"activity": trial.Key, "entrance": "bridge", "guests": []string{guest.session.ID}, "character_id": owner.character}
		fixture.call(t, http.MethodPost, parties, owner.session.AccessToken, invite, nil, http.StatusConflict, "wrong-floor")
		moveDungeonSpatial(t, ctx, ownerLink, ownerConn, ownerWelcome, 2, upper)
		moveDungeonSpatial(t, ctx, guestLink, guestConn, guestWelcome, 1, upper)
		var party dungeons.Party
		fixture.call(t, http.MethodPost, parties, owner.session.AccessToken, invite, &party, http.StatusOK, "bridge-invite")
		fixture.call(t, http.MethodPost, "/v1/dungeon-parties/"+party.ID+"/accept", guest.session.AccessToken, nil, nil, http.StatusOK)
		soloTrial := "/v1/activities/" + trial.Key + "/enter"
		solo := map[string]string{"play": "solo"}
		fixture.call(t, http.MethodPost, soloTrial, guest.session.AccessToken, solo, nil, http.StatusConflict)
		path := parties + "/" + party.ID
		for _, pilot := range []dungeonRewardPilot{owner, guest} {
			fixture.call(t, http.MethodPut, path+"/ready", pilot.session.AccessToken,
				map[string]any{"character_id": pilot.character, "ready": true}, nil, http.StatusOK)
		}
		fixture.call(t, http.MethodPost, path+"/start", owner.session.AccessToken, ownerInput, &party, http.StatusOK)
		var first, second admission.Grant
		fixture.call(t, http.MethodPut, path+"/enter", owner.session.AccessToken, ownerInput, &first, http.StatusOK)
		fixture.call(t, http.MethodPut, path+"/enter", guest.session.AccessToken, guestInput, &second, http.StatusOK)
		if first.Room.ID != second.Room.ID || first.Room.ParentRoom != grant.Room.ID {
			t.Fatalf("invalid 3D party placement: %+v / %+v", first.Room, second.Room)
		}
		joinCampaignFixture(t, ctx, client, first, nil)
		link, connection, welcome := joinCampaignFixture(t, ctx, client, second, nil)
		actor := controlledFixtureActor(welcome.Baseline)
		fighter := combat.ReadView(netcode.ActorState{Data: actor.GetData()})
		if actor.GetY() != upper.Y || fighter.GetCharacterId() != "trial.cloud-trial" || fighter.GetMaxHealth() != 123 {
			t.Fatalf("expected the authored 3D spawn: %+v", actor)
		}
		base := "/v1/rooms/" + first.Room.ID
		original := welcome
		link.Close()
		awaitRecovery(t, ctx, func() bool {
			status, _ := fixture.request(http.MethodGet, base+"/exploration?character_id="+guest.character, guest.session.AccessToken, nil, nil)
			return status == http.StatusForbidden
		})
		fixture.call(t, http.MethodPost, soloTrial, guest.session.AccessToken, solo, nil, http.StatusConflict)
		link, connection, welcome = joinCampaignFixture(t, ctx, client, second, original.ResumeToken)
		if welcome.ActorId != original.ActorId || welcome.Baseline.Epoch != original.Baseline.Epoch {
			t.Fatal("reconnect replaced the player's 3D dungeon seat")
		}
		snapshot := waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message },
			func(packet *wire.Packet) bool {
				return slices.ContainsFunc(packet.GetSnapshot().GetActors(), func(actor *wire.Actor) bool {
					return actor.Id == uint32(spatialGuardBase)+1 && combat.ReadView(netcode.ActorState{Data: actor.Data}).GetMaxHealth() == health
				})
			}).GetSnapshot()
		sendUDP(t, link, connection, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
			Epoch: snapshot.Epoch, Sequence: 1, IssuedTick: snapshot.Tick, Kind: combat.MeleeAction,
			ControlledActorId: snapshot.ControlledActorId, Payload: []byte{1},
		}}})
		status := awaitSpatialDungeonReward(t, fixture, guest, base)
		if status.DungeonRun.Phase != combat.DungeonCleared || !status.Dungeon.Reward.Rule.Point.Position.Near(upper, 0) {
			t.Fatalf("the upper warden did not open its 3D reward: %+v", status)
		}
		const achievements = "/v1/player-save/achievements"
		type achievement struct{ Key, Status string }
		readAchievements := func(pilot dungeonRewardPilot) map[string]string {
			var views []achievement
			fixture.call(t, http.MethodGet, achievements, pilot.session.AccessToken, nil, &views, http.StatusOK)
			byKey := make(map[string]string, len(views))
			for _, view := range views {
				byKey[view.Key] = view.Status
			}
			return byKey
		}
		awaitRecovery(t, ctx, func() bool {
			views := readAchievements(guest)
			return views["warden-guard"] == "claimable" && views["warden-clear"] == "claimable"
		})
		if views := readAchievements(owner); views["warden-guard"] != "in_progress" || views["warden-clear"] != "claimable" {
			t.Fatalf("guard contribution and living clear roster should have different eligibility: %+v", views)
		}
		var medal objectives.ClaimReceipt
		fixture.call(t, http.MethodPost, achievements+"/warden-guard/claim", guest.session.AccessToken, nil, &medal, http.StatusOK)
		if medal.Key != "warden-guard" || !slices.Equal(medal.Reward, []assets.ItemStack{{Key: "warden-achievement", Quantity: 1}}) ||
			readAchievements(guest)["warden-guard"] != "claimed" {
			t.Fatalf("3D guard achievement did not settle: %+v", medal)
		}
		moveDungeonSpatial(t, ctx, link, connection, welcome, 1, lower)
		fixture.call(t, http.MethodPut, base+"/dungeon-reward", guest.session.AccessToken, guestInput, nil, http.StatusConflict)
		moveDungeonSpatial(t, ctx, link, connection, welcome, 2, upper)
		fixture.call(t, http.MethodPut, base+"/dungeon-reward", guest.session.AccessToken, guestInput, nil, http.StatusOK)
		var back admission.Grant
		fixture.call(t, http.MethodPut, base+"/activity-exit", guest.session.AccessToken, guestInput, &back, http.StatusOK)
		_, _, returned := joinCampaignFixture(t, ctx, client, back, nil)
		if back.Room.ID != grant.Room.ID || controlledFixtureActor(returned.Baseline).GetY() != upper.Y {
			t.Fatal("the visitor did not return to the upper entrance of the original world")
		}
		var next gameEntry
		fixture.call(t, http.MethodPost, soloTrial, guest.session.AccessToken, solo, &next, http.StatusOK)
		if next.Grant.Room.ID == first.Room.ID || next.Grant.Room.ParentRoom != "" {
			t.Fatal("returning from the party did not release the guest's activity slot")
		}
	})
	t.Run("mechanism_state", func(t *testing.T) {
		pilot := fixture.createPilot(t)
		token := pilot.session.AccessToken
		var opened struct{ Grant admission.Grant }
		fixture.call(t, http.MethodPost, "/v1/activities/"+puzzle.Key+"/enter", token,
			map[string]string{"play": "solo"}, &opened, http.StatusOK)
		link, connection, welcome := joinCampaignFixture(t, ctx, client, opened.Grant, nil)
		base := "/v1/rooms/" + opened.Grant.Room.ID
		status := func() game.ExplorationStatus {
			var view game.ExplorationStatus
			fixture.call(t, http.MethodGet, base+"/exploration?character_id="+pilot.character, token, nil, &view, http.StatusOK)
			return view
		}
		awaitRecovery(t, ctx, func() bool {
			run := status().DungeonRun
			return run != nil && run.Phase == combat.DungeonFighting && run.Mechanisms["floor"] && !run.Mechanisms["bridge"]
		})
		awaitFighter := func(character string) *wire.Snapshot {
			t.Helper()
			return waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
				actor := controlledFixtureActor(packet.GetSnapshot())
				return actor != nil && combat.ReadView(netcode.ActorState{Data: actor.Data}).GetCharacterId() == character
			}).GetSnapshot()
		}
		changeFighter := func(snapshot *wire.Snapshot, sequence uint64, slot byte) {
			t.Helper()
			sendUDP(t, link, connection, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
				Epoch: snapshot.Epoch, Sequence: sequence, IssuedTick: snapshot.Tick,
				ControlledActorId: snapshot.ControlledActorId, Kind: combat.SwitchFighterAction, Payload: []byte{slot},
			}}})
			result := waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message },
				func(packet *wire.Packet) bool { return packet.GetResult().GetSequence() == sequence }).GetResult()
			if result.GetCode() != wire.ResultCode_RESULT_CODE_APPLIED {
				t.Fatalf("manual dungeon switch returned %v", result)
			}
		}
		changeFighter(awaitFighter(pilot.character), 1, 1)
		changeFighter(awaitFighter("trial.puzzle-trial"), 2, 0)
		awaitFighter(pilot.character)
		set := func(key string, active bool, want int) {
			t.Helper()
			fixture.call(t, http.MethodPut, base+"/dungeon-objective", token,
				map[string]any{"character_id": pilot.character, "objective": key, "active": active}, nil, want)
		}
		set("floor", false, http.StatusConflict)
		set("bridge", true, http.StatusOK)
		awaitFighter("trial.puzzle-trial")
		set("bridge", false, http.StatusOK)
		moveDungeonSpatial(t, ctx, link, connection, welcome, 1, lower)
		set("floor", false, http.StatusOK)
		if view := status(); view.Dungeon != nil || view.DungeonRun.Phase != combat.DungeonFighting {
			t.Fatalf("historical activation incorrectly counted as a solved puzzle: %+v", view)
		}
		moveDungeonSpatial(t, ctx, link, connection, welcome, 2, upper)
		set("bridge", true, http.StatusOK)
		awaitSpatialDungeonReward(t, fixture, pilot, base)
	})
	t.Run("quest_clear_reward", func(t *testing.T) {
		pilot := fixture.createPilot(t)
		token := pilot.session.AccessToken
		const questPath = "/v1/quests/" + questKey
		var quest gamequests.View
		fixture.call(t, http.MethodPut, questPath, token, nil, &quest, http.StatusOK)
		character := map[string]any{"character_id": pilot.character, "attempt": quest.Attempt}
		fixture.call(t, http.MethodPost, questPath+"/enter-world", token, character, nil, http.StatusForbidden)
		var entry struct{ Grant admission.Grant }
		fixture.call(t, http.MethodPost, "/v1/player-save/continue", token, struct{}{}, &entry, http.StatusOK)
		mainLink, _, _ := joinCampaignFixture(t, ctx, client, entry.Grant, nil)
		fixture.call(t, http.MethodPut, "/v1/rooms/"+entry.Grant.Room.ID+"/quests/"+questKey+"/participation", token,
			map[string]any{"character_id": pilot.character, "attempt": quest.Attempt, "interaction_key": "start-bridge"}, &quest, http.StatusOK)
		fixture.call(t, http.MethodPut, "/v1/rooms/"+entry.Grant.Room.ID+"/quests/"+questKey+"/steps/meet/complete", token, character, &quest, http.StatusOK)
		fixture.call(t, http.MethodDelete, "/v1/personal-worlds/"+entry.Grant.Room.WorldID+"/presence/"+pilot.character, token, nil, nil, http.StatusNoContent)
		mainLink.Close()
		var grant admission.Grant
		fixture.call(t, http.MethodPost, questPath+"/enter-world", token, character, nil, http.StatusConflict)
		if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (assets.Delivery, error) {
			writer, err := assets.LockOwnedActiveCharacterTx(ctx, tx, pilot.session.ID, pilot.character)
			if err != nil {
				return assets.Delivery{}, err
			}
			return writer.Deliver(ctx, assets.GoldCurrency, "fixture", "bridge-quest-pass",
				assets.RewardBundle{Items: []assets.ItemStack{{Key: questPass, Quantity: 1}}})
		}); err != nil {
			t.Fatal(err)
		}
		fixture.call(t, http.MethodPost, questPath+"/enter-world", token, character, &grant, http.StatusOK)
		if !grant.Room.Personal || !grant.Room.Unlisted || grant.Room.Capacity != 1 {
			t.Fatalf("quest entered a non-private or multi-seat dungeon: %+v", grant.Room)
		}
		link, conn, welcome := joinCampaignFixture(t, ctx, client, grant, nil)
		base := "/v1/rooms/" + grant.Room.ID
		awaitRecovery(t, ctx, func() bool {
			var view game.ExplorationStatus
			fixture.call(t, http.MethodGet, base+"/exploration?character_id="+pilot.character, token, nil, &view, http.StatusOK)
			return view.DungeonRun != nil && view.DungeonRun.Phase == combat.DungeonFighting
		})
		fixture.call(t, http.MethodPut, base+"/quests/"+questKey+"/steps/solve/complete", token, character, nil, http.StatusConflict)
		sendUDP(t, link, conn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{
			Epoch: welcome.Baseline.Epoch, Sequence: 1, Position: &wire.SpatialPosition{X: lower.X, Y: lower.Y},
		}}})
		waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
			snapshot := packet.GetSnapshot()
			actor := controlledFixtureActor(snapshot)
			return actor != nil && snapshot.LastMoveSequence == 1 && actor.Y == upper.Y
		})
		readQuest := func() gamequests.View {
			var quests []gamequests.View
			fixture.call(t, http.MethodGet, "/v1/quests", token, nil, &quests, http.StatusOK)
			index := slices.IndexFunc(quests, func(view gamequests.View) bool { return view.Key == questKey })
			if index < 0 {
				t.Fatal("task dungeon quest missing from the quest list")
			}
			return quests[index]
		}
		failedWorld := grant.Room.WorldID
		awaitRecovery(t, ctx, func() bool {
			view := readQuest()
			return view.Status == "entered" && view.Current.Key == "solve" && view.WorldID == "" && view.RewardReceipt == nil
		})
		quantity := func(key string) int64 {
			var items int64
			if err := store.DB().QueryRowContext(ctx, `SELECT COALESCE((SELECT quantity FROM item_stacks
				WHERE character_id=$1 AND item_key=$2),0)`, pilot.character, key).Scan(&items); err != nil {
				t.Fatal(err)
			}
			return items
		}
		if quantity(questRewards[0].Key) != 0 || quantity(questPass) != 1 {
			t.Fatal("failed attempt changed the reward or requirement items")
		}
		var retry struct{ Grant admission.Grant }
		fixture.call(t, http.MethodPost, "/v1/player-save/continue", token, struct{}{}, &retry, http.StatusOK)
		grant = retry.Grant
		if grant.Room.WorldID == failedWorld {
			t.Fatal("retry reused the failed quest dungeon")
		}
		joinCampaignFixture(t, ctx, client, grant, nil)
		base = "/v1/rooms/" + grant.Room.ID
		awaitRecovery(t, ctx, func() bool {
			var view game.ExplorationStatus
			fixture.call(t, http.MethodGet, base+"/exploration?character_id="+pilot.character, token, nil, &view, http.StatusOK)
			return view.DungeonRun != nil && view.DungeonRun.Phase == combat.DungeonFighting
		})
		fixture.call(t, http.MethodPut, base+"/dungeon-objective", token,
			map[string]string{"character_id": pilot.character, "objective": "bridge"}, nil, http.StatusOK)
		awaitRecovery(t, ctx, func() bool {
			view := readQuest()
			return view.Status == "completed" && view.RewardReceipt != nil && slices.Equal(view.RewardReceipt.Items, questRewards)
		})
		if quantity(questRewards[0].Key) != 1 || quantity(questPass) != 0 {
			t.Fatal("the quest dungeon's completion did not consume the pass and credit the reward")
		}
		awaitRecovery(t, ctx, func() bool {
			var held bool
			err := store.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM hosted_seats WHERE room_id=$1 AND character_id=$2)`,
				grant.Room.ID, pilot.character).Scan(&held)
			return err == nil && !held
		})
		fixture.call(t, http.MethodPost, "/v1/player-save/continue", token, struct{}{}, &entry, http.StatusOK)
		_, _, back := joinCampaignFixture(t, ctx, client, entry.Grant, nil)
		if actor := controlledFixtureActor(back.Baseline); entry.Grant.Room.Mode != "expedition" ||
			actor.GetX() != returnPoint.X || actor.GetY() != returnPoint.Y || actor.GetZ() != returnPoint.Z {
			t.Fatalf("wrong configured quest completion return: %+v / %+v", entry.Grant.Room, actor)
		}
		var available []game.Activity
		fixture.call(t, http.MethodGet, "/v1/activities", token, nil, &available, http.StatusOK)
		if slices.ContainsFunc(available, func(activity game.Activity) bool { return activity.Key == questMap.Key }) {
			t.Fatal("quest dungeon appeared in the public activity list")
		}
	})
	t.Run("side_dialogue_resume_and_exit", func(t *testing.T) {
		pilot := fixture.createPilot(t)
		token := pilot.session.AccessToken
		var entry struct {
			Grant    admission.Grant
			Dialogue *game.QuestDialogue
		}
		fixture.call(t, http.MethodPost, "/v1/player-save/continue", token, struct{}{}, &entry, http.StatusOK)
		main, conn, welcome := joinCampaignFixture(t, ctx, client, entry.Grant, nil)
		spawn := controlledFixtureActor(welcome.Baseline)
		sendUDP(t, main, conn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{
			Epoch: welcome.Baseline.Epoch, Sequence: 1, X: 1,
		}}})
		waitForUDP(t, ctx, main, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
			actor := controlledFixtureActor(packet.GetSnapshot())
			return actor != nil && actor.GetX() != spawn.X
		})
		fixture.call(t, http.MethodDelete, "/v1/personal-worlds/"+entry.Grant.Room.WorldID+"/presence/"+pilot.character, token, nil, nil, http.StatusNoContent)
		main.Close()
		var origin game.PlayerSave
		fixture.call(t, http.MethodGet, "/v1/player-save", token, nil, &origin, http.StatusOK)
		if origin.Position.X == spawn.X {
			t.Fatal("no departure position was captured in the main map")
		}
		questPath := "/v1/quests/" + dialogueQuest
		var quest gamequests.View
		fixture.call(t, http.MethodPut, questPath, token, nil, &quest, http.StatusOK)
		character := map[string]any{"character_id": pilot.character, "attempt": quest.Attempt}
		var grant admission.Grant
		fixture.call(t, http.MethodPost, questPath+"/enter-world", token, character, &grant, http.StatusOK)
		link, _, scene := joinCampaignFixture(t, ctx, client, grant, nil)
		base := "/v1/rooms/" + grant.Room.ID + "/quests/" + dialogueQuest
		fixture.call(t, http.MethodPut, base+"/steps/memory/dialogue", token, character, nil, http.StatusOK)
		link.Close()
		again, _, restored := joinCampaignFixture(t, ctx, client, grant, scene.ResumeToken)
		if restored.ActorId != scene.ActorId {
			t.Fatal("short disconnect replaced the original seat")
		}
		fixture.call(t, http.MethodDelete, "/v1/personal-worlds/"+grant.Room.WorldID+"/presence/"+pilot.character, token, nil, nil, http.StatusNoContent)
		again.Close()
		entry.Dialogue = nil
		fixture.call(t, http.MethodPost, "/v1/player-save/continue", token, struct{}{}, &entry, http.StatusOK)
		if entry.Grant.Room.Mode != dialogueMap.Key || entry.Dialogue == nil || entry.Dialogue.Node != "memory-start" || entry.Dialogue.Scene != "bridge" {
			t.Fatalf("side quest scene or dialogue was lost after releasing its seat: %+v", entry)
		}
		joinCampaignFixture(t, ctx, client, entry.Grant, nil)
		base = "/v1/rooms/" + entry.Grant.Room.ID + "/quests/" + dialogueQuest
		fixture.call(t, http.MethodDelete, base+"/participation", token, character, nil, http.StatusOK)
		fixture.call(t, http.MethodPost, "/v1/player-save/continue", token, struct{}{}, &entry, http.StatusOK)
		_, _, back := joinCampaignFixture(t, ctx, client, entry.Grant, nil)
		actor := controlledFixtureActor(back.Baseline)
		if entry.Grant.Room.Mode != origin.ResumeMap || actor.GetX() != origin.Position.X || actor.GetY() != origin.Position.Y || actor.GetZ() != origin.Position.Z {
			t.Fatalf("wrong origin on voluntary task exit: %+v / %+v", origin.Position, actor)
		}
	})
}

func moveDungeonSpatial(t *testing.T, ctx context.Context, link *gns.Endpoint, connection netcode.Connection, welcome *wire.Welcome,
	sequence uint64, point spatial.Point) {
	t.Helper()
	sendUDP(t, link, connection, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{
		Epoch: welcome.Baseline.Epoch, Sequence: sequence, Position: &wire.SpatialPosition{X: point.X, Y: point.Y, Z: point.Z},
	}}})
	waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
		snapshot := packet.GetSnapshot()
		actor := controlledFixtureActor(snapshot)
		return actor != nil && actor.X == point.X && actor.Y == point.Y && actor.Z == point.Z
	})
}

func awaitSpatialDungeonReward(t *testing.T, fixture dungeonRewardFixture, pilot dungeonRewardPilot, base string) game.ExplorationStatus {
	t.Helper()
	var view game.ExplorationStatus
	awaitRecovery(t, fixture.ctx, func() bool {
		fixture.call(t, http.MethodGet, base+"/exploration?character_id="+pilot.character, pilot.session.AccessToken, nil, &view, http.StatusOK)
		return view.Dungeon != nil && view.Dungeon.Reward != nil
	})
	return view
}
