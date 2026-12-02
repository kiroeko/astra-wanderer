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
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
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
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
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
	layouts = append(layouts, sourceLayout, trial, puzzle)
	rawMaps, err := json.Marshal(map[string]any{"format_version": 1, "maps": layouts})
	if err != nil {
		t.Fatal(err)
	}
	mapFile := filepath.Join(work, "dungeon-spatial-maps.json")
	if err := os.WriteFile(mapFile, rawMaps, 0o600); err != nil {
		t.Fatal(err)
	}
	health, damage, off := int32(11), int32(0), false
	reward := &game.DungeonReward{Delivery: game.DungeonRewardStation, Point: &game.DungeonRewardPoint{Position: upper, Radius: 800},
		Grant: game.DungeonAssets{Item: assets.ItemStack{Key: "skyway-medal", Quantity: 1}}}
	settings, err := json.Marshal(map[string]any{"format_version": 1, "database": map[string]string{"dsn": dsn},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true, "dll": dll,
			"cluster_key": rand.Text() + rand.Text(), "exploration_config": mapFile, "effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": map[string]any{"enabled_modes": []string{"expedition", "forest-chamber", sourceLayout.Key, trial.Key, puzzle.Key},
			"worlds": map[string]game.WorldPolicy{sourceLayout.Key: {Lifetime: game.WorldPermanent}},
			"objectives": []game.ObjectiveDefinition{
				{Key: "warden-guard", Name: "Bridge warden", Kind: "achievement", Event: "guard_defeat",
					Map: trial.Key, Source: "bridge-warden", Target: 1, Reward: []assets.ItemStack{{Key: "warden-achievement", Quantity: 1}}},
				{Key: "warden-clear", Name: "Bridge trial", Kind: "achievement", Event: "dungeon_clear",
					Map: trial.Key, Target: 1, Reward: []assets.ItemStack{{Key: "bridge-achievement", Quantity: 1}}},
			},
			"activities": map[string]game.ActivityRule{
				trial.Key: {Solo: true, Multiplayer: true, Players: 2, Dungeon: &game.DungeonRule{
					Entrances: []game.DungeonEntrance{{Key: "bridge", Map: sourceLayout.Key, Position: upper, Radius: 800}},
					Guards:    []string{"bridge-warden"}, Reward: reward,
					GuardProfiles: map[string]combat.FighterAttributes{"bridge-warden": {MaxHealth: &health, Damage: &damage}},
				}},
				puzzle.Key: {Solo: true, Dungeon: &game.DungeonRule{StreamMap: true, Reward: reward,
					Mechanisms: []exploration.DungeonMechanism{
						{DungeonInteraction: exploration.DungeonInteraction{Key: "bridge", Position: upper, Radius: 800}},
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
	t.Run("linked_combat", func(t *testing.T) {
		owner, guest := fixture.createPilot(t), fixture.createPilot(t)
		world, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (worlds.Snapshot, error) {
			world, err := worlds.OpenTx(ctx, tx, owner.session.ID, sourceLayout.Key, true, []byte("{}"))
			if err != nil {
				return worlds.Snapshot{}, err
			}
			spawn := sourceLayout.Spatial.Camp
			_, err = tx.ExecContext(ctx, "INSERT INTO player_main_worlds (world_id,safe_x,safe_y,safe_z) VALUES ($1,$2,$3,$4)",
				world.ID, spawn.X, spawn.Y, spawn.Z)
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
		fixture.call(t, http.MethodPost, "/v1/player-save/world-visits/"+owner.session.ID, guest.session.AccessToken, struct{}{}, nil, http.StatusNoContent)
		fixture.call(t, http.MethodPut, "/v1/personal-worlds/"+world.ID+"/visit-requests/"+guest.session.ID,
			owner.session.AccessToken, map[string]bool{"allow": true}, nil, http.StatusNoContent)
		var visitor admission.Grant
		fixture.call(t, http.MethodPost, "/v1/personal-worlds/"+world.ID+"/visit", guest.session.AccessToken, guestInput, &visitor, http.StatusOK)
		guestLink, guestConn, guestWelcome := joinCampaignFixture(t, ctx, client, visitor, nil)
		moveDungeonSpatial(t, ctx, ownerLink, ownerConn, ownerWelcome, 1, lower)
		parties := "/v1/rooms/" + grant.Room.ID + "/dungeon-parties"
		invite := map[string]any{"activity": trial.Key, "entrance": "bridge", "guests": []string{guest.session.ID}, "character_id": owner.character}
		fixture.call(t, http.MethodPost, parties, owner.session.AccessToken, invite, nil, http.StatusConflict, "wrong-floor")
		moveDungeonSpatial(t, ctx, ownerLink, ownerConn, ownerWelcome, 2, upper)
		moveDungeonSpatial(t, ctx, guestLink, guestConn, guestWelcome, 1, upper)
		var party game.DungeonParty
		fixture.call(t, http.MethodPost, parties, owner.session.AccessToken, invite, &party, http.StatusOK, "bridge-invite")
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
		if actor := controlledFixtureActor(welcome.Baseline); actor.GetY() != upper.Y {
			t.Fatalf("expected the authored 3D spawn: %+v", actor)
		}
		snapshot := waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message },
			func(packet *wire.Packet) bool {
				return slices.ContainsFunc(packet.GetSnapshot().GetActors(), func(actor *wire.Actor) bool {
					return actor.Id == uint32(spatialGuardBase)+1 && combat.ReadView(netcode.ActorState{Data: actor.Data}).GetMaxHealth() == 11
				})
			}).GetSnapshot()
		sendUDP(t, link, connection, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
			Epoch: snapshot.Epoch, Sequence: 1, IssuedTick: snapshot.Tick, Kind: combat.MeleeAction,
			ControlledActorId: snapshot.ControlledActorId, Payload: []byte{1},
		}}})
		base := "/v1/rooms/" + first.Room.ID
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
		var medal game.AchievementClaimReceipt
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
		set := func(key string, active bool, want int) {
			t.Helper()
			fixture.call(t, http.MethodPut, base+"/dungeon-objective", token,
				map[string]any{"character_id": pilot.character, "objective": key, "active": active}, nil, want)
		}
		set("floor", false, http.StatusConflict)
		set("bridge", true, http.StatusOK)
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
