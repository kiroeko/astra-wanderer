//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestSpatialWorldUsesLockedLootRankAndRefreshesOnDemand(t *testing.T) {
	lib := expeditionLibrary(t)
	maps, err := exploration.Load("")
	if err != nil {
		t.Fatal(err)
	}
	layout := maps[slices.IndexFunc(maps, func(layout exploration.Layout) bool { return layout.Key == "skyway" })]
	scaling := exploration.DefaultEncounterScaling()
	layout.EncounterScaling = &scaling
	layout.OrdinaryGuardRespawnSeconds = 1
	layout.GuardSpawnKeys = []string{"ground", "bridge", "ledge", "underground"}
	layout.WorldLoot = make(exploration.WorldLootTable)
	for rank := uint32(1); rank <= exploration.MaxWorldLevel; rank++ {
		layout.WorldLoot[rank] = []exploration.LootEntry{{Item: "bridge-material", Probability: exploration.DropProbabilityScale,
			MinQuantity: int64(rank), MaxQuantity: int64(rank)}}
	}
	handle, err := lib.NewSpatialExpedition(&layout, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	world := handle.(*spatialExpedition)
	user := netcode.PlayerInput{Actor: 1, Observing: true, Position: &netcode.SpatialPosition{X: -400, Y: 4000}}
	strike := netcode.Command{Actor: 1, Kind: 1, Payload: []byte{1}}
	step := func(input netcode.TickInput) netcode.Frame {
		t.Helper()
		frame, err := world.Step(input, nil)
		if err != nil {
			t.Fatal(err)
		}
		return frame
	}
	initial := exploration.WorldRank{Level: 2, Revision: 1}
	step(netcode.TickInput{Tick: 1, InitialWorldData: exploration.EncodeRoomStart(initial, nil),
		Seats: []netcode.SeatChange{{Actor: 1, Join: true}}, Players: []netcode.PlayerInput{user}, Commands: []netcode.Command{strike}})
	if encounter := world.state.GuardEncounters[1]; encounter.Level != 2 || encounter.MaxHealth <= world.guards[1].Health {
		t.Fatalf("the upper guard did not lock the owner rank: %+v", encounter)
	}
	higher := exploration.WorldRank{Level: 3, Revision: 2}
	step(netcode.TickInput{Tick: 2, Players: []netcode.PlayerInput{user}, Signals: []netcode.RoomSignal{
		{Name: exploration.WorldRankSignal, Payload: higher.Encode()},
	}})
	var defeated netcode.Tick
	for tick := netcode.Tick(100); tick <= 1000 && defeated == 0; tick += 100 {
		frame := step(netcode.TickInput{Tick: tick, Players: []netcode.PlayerInput{user}, Commands: []netcode.Command{strike}})
		if !slices.ContainsFunc(frame.Events, func(event netcode.WorldEvent) bool { return event.Kind == ArenaDefeatedEvent }) {
			continue
		}
		result, err := layout.ResolveGuardRewards(netcode.RoomEvents{Room: "bridge", Epoch: 44, Tick: tick, OccurredAt: time.Now(),
			Members: []netcode.RoomMember{{Actor: 1, Principal: "traveler", State: netcode.MemberConnected}}, Events: frame.Events}, ArenaDefeatedEvent)
		if err != nil || len(result.Drops) != 1 || result.Drops[0].Height != 4000 || result.Drops[0].Reward.Quantity != 2 {
			t.Fatalf("spatial drop lost height or the encounter rank: %+v (%v)", result, err)
		}
		defeated = tick
	}
	if defeated == 0 {
		t.Fatal("spatial guard was never defeated")
	}
	step(netcode.TickInput{Tick: defeated + 60, Players: []netcode.PlayerInput{user}, Commands: []netcode.Command{strike}})
	if encounter := world.state.GuardEncounters[1]; encounter.Level != 3 {
		t.Fatalf("respawned guard did not use the new world rank: %+v", encounter)
	}
}

func TestSpatialQuestGuardCreditsBothPlayersAcrossCheckpoint(t *testing.T) {
	lib := expeditionLibrary(t)
	layouts, err := exploration.Load("")
	if err != nil {
		t.Fatal(err)
	}
	layout := layouts[slices.IndexFunc(layouts, func(layout exploration.Layout) bool { return layout.Key == "skyway" })]
	scaling := exploration.DefaultEncounterScaling()
	layout.EncounterScaling = &scaling
	open := func() *spatialExpedition {
		t.Helper()
		world, err := lib.NewSpatialExpedition(&layout, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = world.Close() })
		return world.(*spatialExpedition)
	}
	point := &netcode.SpatialPosition{X: -400, Y: 4000}
	players := []netcode.PlayerInput{{Actor: 1, Observing: true, Position: point}, {Actor: 2, Observing: true, Position: point}}
	strike := netcode.Command{Actor: 1, Kind: 1, Payload: []byte{1}}
	first := open()
	_, err = first.Step(netcode.TickInput{Tick: 1,
		Seats:   []netcode.SeatChange{{Actor: 1, Join: true}, {Actor: 2, Join: true}},
		Players: players, Commands: []netcode.Command{strike}}, nil)
	if err != nil || first.health(1) == 0 {
		t.Fatalf("the first hit must leave the task guard alive: %v", err)
	}
	checkpoint, err := first.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	restored := open()
	if err := restored.RestoreReplayState(checkpoint); err != nil {
		t.Fatal(err)
	}
	strike.Actor = 2
	for tick := netcode.Tick(100); tick <= 1000; tick += 100 {
		frame, err := restored.Step(netcode.TickInput{Tick: tick, Players: players, Commands: []netcode.Command{strike}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if restored.health(1) != 0 {
			continue
		}
		result, err := layout.ResolveGuardRewards(netcode.RoomEvents{Room: "bridge-quest", Epoch: 1, Tick: tick, OccurredAt: time.Now(),
			Members: []netcode.RoomMember{{Actor: 1, Principal: "first"}, {Actor: 2, Principal: "second"}}, Events: frame.Events}, ArenaDefeatedEvent)
		if err != nil || len(result.Drops) != 0 || len(result.Defeats) != 1 ||
			!slices.Equal(result.Defeats[0].Contributors, []string{"first", "second"}) {
			t.Fatalf("a task-only guard lost the defeat or its first contributor: %+v (%v)", result, err)
		}
		return
	}
	t.Fatal("the second player never defeated the task guard")
}

func TestSpatialExpeditionFlightCombatAndResidency(t *testing.T) {
	lib := expeditionLibrary(t)
	layouts, err := exploration.Load("")
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(layouts, func(layout exploration.Layout) bool { return layout.Key == "skyway" })
	if index < 0 {
		t.Fatal("missing built-in Skyway")
	}
	layout := &layouts[index]
	regionID := func(name string) uint32 {
		t.Helper()
		id := slices.IndexFunc(layout.Spatial.Simulation.Regions, func(region spatial.SimulationRegion) bool { return region.ID == name })
		if id < 0 {
			t.Fatalf("missing simulation region %q", name)
		}
		return uint32(id)
	}
	open := func() *spatialExpedition {
		t.Helper()
		world, err := lib.NewSpatialExpedition(layout, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = world.Close() })
		return world.(*spatialExpedition)
	}
	w := open()
	step := func(input netcode.TickInput) netcode.Frame {
		t.Helper()
		frame, err := w.Step(input, nil)
		if err != nil {
			t.Fatal(err)
		}
		return frame
	}
	move := func(actor netcode.ActorID, point spatial.Point) netcode.PlayerInput {
		return netcode.PlayerInput{Actor: actor, Observing: true,
			Position: &netcode.SpatialPosition{X: point.X, Y: point.Y, Z: point.Z}}
	}
	camp := layout.Spatial.Camp
	join := []netcode.SeatChange{{Actor: 1, Join: true}, {Actor: 2, Join: true}}
	step(netcode.TickInput{Tick: 1, Seats: join, Players: []netcode.PlayerInput{move(1, camp), move(2, camp)}})
	if len(w.active) != 0 {
		t.Fatal("spawn should leave the distant combat tiles cold")
	}

	below := spatial.Point{X: -400}
	above := spatial.Point{X: -400, Y: 4_000}
	strike := netcode.Command{Actor: 1, Kind: 1, Payload: []byte{1}}
	frame := step(netcode.TickInput{Tick: 2, Players: []netcode.PlayerInput{move(1, below), move(2, above)}, Commands: []netcode.Command{strike}})
	if len(frame.Events) != 1 || frame.Events[0].Target != spatialGuardBase || w.health(0) != 30 || w.health(1) != 45 {
		t.Fatalf("one strike must hit only the lower cylinder once, got %+v health %d/%d", frame.Events, w.health(0), w.health(1))
	}
	if !layout.SpatialActorsVisible(frame.Actors[0], frame.Actors[1]) {
		t.Fatal("bridge observers should share the near vertical AOI")
	}

	sky := spatial.Point{X: 10_000, Y: 22_000, Z: -3_000}
	step(netcode.TickInput{Tick: 3, Players: []netcode.PlayerInput{move(1, sky), move(2, sky)}})
	step(netcode.TickInput{Tick: 104, Players: []netcode.PlayerInput{move(1, sky), move(2, sky)}})
	if len(w.active) != 0 || len(w.state.Resident) != 0 || len(w.warmActors) != 0 {
		t.Fatalf("high flight must leave ground cold, got %v / %v", w.active, w.state.Resident)
	}
	down := spatial.Point{X: sky.X, Y: 17_000, Z: sky.Z}
	step(netcode.TickInput{Tick: 105, Players: []netcode.PlayerInput{move(1, down), move(2, sky)}})
	if len(w.active) != 0 || w.state.Resident[regionID("ledge-target")].WarmUntil < 105 {
		t.Fatalf("descending must prewarm the ledge without activating its guard: %v", w.state.Resident)
	}
	ledge := spatial.Point{X: sky.X, Y: 10_000, Z: sky.Z}
	step(netcode.TickInput{Tick: 106, Players: []netcode.PlayerInput{move(1, ledge), move(2, sky)}})
	if _, ok := w.active[2]; !ok {
		t.Fatal("landing did not activate the ledge guard")
	}

	beforeVault := spatial.Point{X: 12_200}
	beyondVault := spatial.Point{X: 19_500}
	step(netcode.TickInput{Tick: 107, Players: []netcode.PlayerInput{move(1, beforeVault)}})
	frame = step(netcode.TickInput{Tick: 108, Players: []netcode.PlayerInput{move(1, beyondVault)}})
	if w.state.Seats[1].Position != beforeVault {
		t.Fatal("a proposal crossed the protected vault with both endpoints outside")
	}
	if len(frame.Events) != 1 || frame.Events[0].Kind != SpatialProtectionDeniedEvent || frame.Events[0].Source != 1 ||
		frame.Events[0].Recipients == nil || frame.Events[0].Recipients.Only == nil || len(frame.Events[0].Recipients.Only) != 0 {
		t.Fatalf("expected one host-only vault denial: %+v", frame.Events)
	}
	var denial protectionDenial
	if err := json.Unmarshal(frame.Events[0].ServerData, &denial); err != nil ||
		denial != (protectionDenial{Map: layout.Key, MapRevision: layout.Spatial.Revision(), Reason: "vault_locked",
			Before: beforeVault, After: beforeVault, Proposed: beyondVault}) {
		t.Fatalf("incorrect denial evidence: %+v, %v", denial, err)
	}
	chest := layout.Spatial.Vaults[0].Chest
	check := netcode.Command{Actor: 1, Kind: spatial.InspectVaultAction, Payload: make([]byte, 4)}
	frame = step(netcode.TickInput{Tick: 109, Players: []netcode.PlayerInput{move(1, chest)}, Commands: []netcode.Command{check}})
	if frame.CommandApplied[0] || w.state.Seats[1].Position != beforeVault || len(frame.Events) != 0 {
		t.Fatal("unauthorized chest access or repeated denial sample within one second")
	}
	key := layout.Spatial.Vaults[0].Key
	frame = step(netcode.TickInput{Tick: 110, Players: []netcode.PlayerInput{move(1, key)}, Commands: []netcode.Command{check}})
	if !frame.CommandApplied[0] || frame.CommandResponses[0][0] != 1 {
		t.Fatal("key did not authorize its owner")
	}
	peerCheck := check
	peerCheck.Actor = 2
	frame = step(netcode.TickInput{Tick: 111, Players: []netcode.PlayerInput{move(1, chest), move(2, chest)}, Commands: []netcode.Command{check, peerCheck}})
	if !frame.CommandApplied[0] || frame.CommandApplied[1] || frame.CommandResponses[0][0] != 2 ||
		w.state.Seats[2].Position != sky {
		t.Fatal("vault must be per seat and resolve before reward visibility")
	}
	step(netcode.TickInput{Tick: 112, Players: []netcode.PlayerInput{move(1, spatial.Point{X: 1 << 30, Y: 1 << 30})}})
	if w.state.Seats[1].Position != chest {
		t.Fatal("out-of-bounds proposal was installed")
	}

	saved, err := w.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	restored := open()
	if err := restored.RestoreReplayState(saved); err != nil {
		t.Fatal(err)
	}
	if restored.state.Seats[2].Position != sky || restored.health(0) != 30 ||
		restored.state.Seats[1].Vaults[0] != vaultKey|vaultClaimed {
		t.Fatal("checkpoint lost XYZ, dormant guard health or vault receipt")
	}
	newJoin, _ := json.Marshal(combat.PlayerProfile{Spawn: &combat.SpawnPosition{X: chest.X, Z: chest.Z}})
	frame = step(netcode.TickInput{Tick: 113, Seats: []netcode.SeatChange{{Actor: 3, Join: true, Initial: newJoin}}})
	spawn := frame.Actors[2]
	if spawn.ID != 3 || spawn.X != camp.X || spawn.Y != camp.Y {
		t.Fatalf("old protected location did not fall back to camp: %+v", spawn)
	}

	t.Run("enclosed area warms activates and cools independently", func(t *testing.T) {
		cave := regionID("underground-target")
		guard := w.regionGuards[cave][0]
		step(netcode.TickInput{Tick: 114, Players: []netcode.PlayerInput{move(1, spatial.Point{X: 20_600, Z: -8_000})}})
		if _, loaded := w.state.Resident[cave]; loaded {
			t.Fatal("passing over the cave loaded its gameplay state")
		}
		terrainPrefetch := spatial.Point{X: 21_000, Z: -8_000}
		if !layout.Spatial.Terrain.PrefetchLinks[0].Trigger.Contains(terrainPrefetch) {
			t.Fatal("fixture must cross the terrain prefetch trigger first")
		}
		step(netcode.TickInput{Tick: 115, Players: []netcode.PlayerInput{move(1, terrainPrefetch)}})
		if _, loaded := w.state.Resident[cave]; loaded {
			t.Fatal("terrain prefetch warmed the simulation region")
		}
		entrance := spatial.Point{X: 22_500, Z: -8_000}
		step(netcode.TickInput{Tick: 116, Players: []netcode.PlayerInput{move(1, entrance)}})
		if w.state.Resident[cave].WarmUntil <= 116 || w.state.Resident[cave].ActiveUntil != 0 ||
			w.state.GuardUntil[guard] != 0 {
			t.Fatalf("entrance should only prewarm the cave: %+v", w.state.Resident)
		}
		inside := entrance
		inside.Y = -4_300
		frame := step(netcode.TickInput{Tick: 117, Players: []netcode.PlayerInput{move(1, entrance), move(2, inside)}})
		if _, active := w.active[guard]; !active || frame.Actors[1].Space == 0 || layout.SpatialActorsVisible(frame.Actors[0], frame.Actors[1]) {
			t.Fatal("cave observer must activate its guard without joining the surface observer's AOI")
		}
		lease := w.state.Resident[cave]
		caveGrace := w.residencyTicks(layout.Spatial.Simulation.Areas[0].Residency.ActiveGraceMS)
		if lease.ActiveUntil != 117+caveGrace {
			t.Fatalf("expected the cave's own active grace, got %+v", lease)
		}
		checkpoint, err := w.SaveReplayState()
		if err != nil {
			t.Fatal(err)
		}
		resumed := open()
		if err := resumed.RestoreReplayState(checkpoint); err != nil {
			t.Fatal(err)
		}
		if resumed.state.Seats[2].Space != 1 || resumed.warmActors[guard].Space != 1 || resumed.state.Resident[cave] != lease {
			t.Fatal("checkpoint lost the enclosed area or its residency")
		}
		step(netcode.TickInput{Tick: 118, Players: []netcode.PlayerInput{move(1, camp), move(2, sky)}})
		if _, active := w.active[guard]; !active {
			t.Fatal("the short active grace must retain a guard across the exit boundary")
		}
		step(netcode.TickInput{Tick: lease.ActiveUntil + 1})
		if _, active := w.active[guard]; active || w.warmActors[guard].ID == 0 {
			t.Fatal("after active grace, the guard should be prepared but outside simulation")
		}
		step(netcode.TickInput{Tick: lease.WarmUntil + 1})
		if _, loaded := w.state.Resident[cave]; loaded || w.warmActors[guard].ID != 0 {
			t.Fatal("the cold cave retained runtime state")
		}
	})

	t.Run("retessellating terrain preserves simulation residency", func(t *testing.T) {
		altered := *layout
		definition := *layout.Spatial
		definition.Terrain.Chunks = []spatial.SceneChunk{{ID: "merged-terrain", Bounds: definition.Bounds}}
		definition.Terrain.Areas = nil
		definition.Terrain.PrefetchLinks = nil
		definition.Terrain.RetainMS = 6000
		altered.Spatial = &definition
		baseline := open()
		world, err := lib.NewSpatialExpedition(&altered, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer world.Close()
		repartitioned := world.(*spatialExpedition)
		steps := []netcode.TickInput{
			{Tick: 1, Seats: []netcode.SeatChange{{Actor: 1, Join: true}}, Players: []netcode.PlayerInput{move(1, spatial.Point{X: 22_500, Z: -8_000})}},
			{Tick: 2, Players: []netcode.PlayerInput{move(1, spatial.Point{X: 22_500, Y: -4_300, Z: -8_000})}},
			{Tick: 3, Players: []netcode.PlayerInput{move(1, camp)}},
			{Tick: 200},
		}
		for _, input := range steps {
			for _, room := range []*spatialExpedition{baseline, repartitioned} {
				if _, err := room.Step(input, nil); err != nil {
					t.Fatal(err)
				}
			}
			if !maps.Equal(baseline.state.Resident, repartitioned.state.Resident) || !maps.Equal(baseline.active, repartitioned.active) {
				t.Fatalf("terrain layout influenced server residency at tick %d", input.Tick)
			}
			if input.Tick == 1 && repartitioned.state.Resident[regionID("underground-target")].WarmUntil <= input.Tick {
				t.Fatal("simulation prewarm requires a terrain chunk or link")
			}
		}
	})
}

func TestSpatialDungeonOutgoingFighterStillTakesItsHit(t *testing.T) {
	lib := expeditionLibrary(t)
	layouts, err := exploration.Load("")
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(layouts, func(layout exploration.Layout) bool { return layout.Key == "skyway" })
	if index < 0 {
		t.Fatal("missing Skyway layout")
	}
	layout := layouts[index]
	layout.Capacity = 1
	layout.Dungeon = &exploration.DungeonScenario{Targets: []uint32{2}, LoadSeconds: 180, StreamMap: true}
	open := func() *spatialExpedition {
		t.Helper()
		world, err := lib.NewSpatialExpedition(&layout, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = world.Close() })
		return world.(*spatialExpedition)
	}
	w := open()
	health := int32(1)
	profile := combat.PlayerProfile{Spawn: &combat.SpawnPosition{X: -400}, SpawnY: 4_000,
		Formation: &combat.FormationAdmission{ID: "lineup", Active: "a", Members: []combat.FormationMember{
			{ID: "a", Template: "vanguard", Profile: combat.PlayerProfile{Health: &health}},
			{ID: "b", Template: "vanguard"},
		}}}
	raw, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	step := func(input netcode.TickInput) netcode.Frame {
		t.Helper()
		frame, err := w.Step(input, nil)
		if err != nil {
			t.Fatal(err)
		}
		return frame
	}
	player := netcode.PlayerInput{Actor: 1, Observing: true}
	step(netcode.TickInput{Tick: 1, Seats: []netcode.SeatChange{{Actor: 1, Join: true, Initial: raw}}, Players: []netcode.PlayerInput{player}})
	player.ObservedSnapshot = 1
	player.SceneReady = true
	step(netcode.TickInput{Tick: 2, Players: []netcode.PlayerInput{player}})
	old := w.state.Seats[1].fighter().Actor
	player.Position = &netcode.SpatialPosition{X: 1_200, Y: 4_000}
	frame := step(netcode.TickInput{Tick: 3, Players: []netcode.PlayerInput{player},
		Commands: []netcode.Command{{Actor: 1, ControlledActor: old, Kind: combat.SwitchFighterAction, Payload: []byte{1}}}})
	if !frame.CommandApplied[0] {
		t.Fatal("the fighter switch was rejected")
	}
	formation := w.state.Seats[1].Formation
	if formation.Active != 1 || formation.Bodies[0].Health != 0 || formation.Bodies[0].WithdrawUntil == 0 ||
		formation.Bodies[1].Health != 200 || w.state.Dungeon.Phase != combat.DungeonFighting {
		t.Fatalf("an attack at the old fighter was applied to the current fighter: %+v", formation)
	}
	encoded, err := w.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	restored := open()
	if err := restored.RestoreReplayState(encoded); err != nil {
		t.Fatal(err)
	}
	if restored.state.Seats[1].Formation.Bodies[0].Health != 0 || restored.state.Seats[1].fighter().Actor != formation.Bodies[1].Actor {
		t.Fatal("the replay did not preserve the independent bodies")
	}
}
