//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func residencyRect(minX, minZ, maxX, maxZ int32) exploration.Rect {
	return exploration.Rect{Min: exploration.Point{X: minX, Z: minZ}, Max: exploration.Point{X: maxX, Z: maxZ}}
}

func residencyLayout(coldCount int) exploration.Layout {
	layout := exploration.Layout{
		Key: "residency", Name: "Residency", Capacity: 8,
		Bounds: residencyRect(-8_000, -8_000, 80_000, 80_000),
		Camp:   exploration.Point{X: 900, Z: 500},
		Guards: []exploration.Point{{X: 1_200, Z: 850}}, DetectionRange: 100,
		Blockers:   []exploration.Rect{residencyRect(1_050, 480, 1_070, 530)},
		RecordGrid: &netcode.RecordGrid{CellSize: 1_000, Radius: 1, IdleGraceTicks: 2},
	}
	for i := range coldCount {
		x, z := int32(26_000+i%45*1_000), int32(26_000+i/45*1_000)
		layout.Guards = append(layout.Guards, exploration.Point{X: x + 150, Z: z + 160})
		layout.Blockers = append(layout.Blockers, residencyRect(x+20, z+20, x+40, z+40))
	}
	return layout
}

func residencyWorld(t testing.TB, lib *Library, layout exploration.Layout) *expedition {
	t.Helper()
	world, err := lib.NewExpeditionLayout(&layout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { world.Close() })
	e := world.(*expedition)
	frame, err := e.InitialFrame()
	if err != nil || len(frame.Actors) != 0 || len(frame.RegionChanges) != 0 {
		t.Fatalf("a room without observers materialized an initial world: %+v, error %v", frame, err)
	}
	return e
}

func residencyStep(t testing.TB, e *expedition, input netcode.TickInput) netcode.Frame {
	t.Helper()
	input.Tick = e.tick + 1
	frame, err := e.Step(input, nil)
	if err != nil {
		t.Fatal(err)
	}
	return frame
}

func residencyActor(t *testing.T, frame netcode.Frame, id netcode.ActorID) netcode.ActorState {
	t.Helper()
	for _, actor := range frame.Actors {
		if actor.ID == id {
			return actor
		}
	}
	t.Fatalf("actor %d is absent from frame: %+v", id, frame.Actors)
	return netcode.ActorState{}
}

func TestExpeditionBlockedSeamDoesNotWakeTheFarGuard(t *testing.T) {
	layout := residencyLayout(0)
	layout.Camp.X = 980
	layout.Guards = []exploration.Point{{X: 2_200, Z: 500}}
	layout.Blockers = []exploration.Rect{residencyRect(1_000, 480, 1_001, 530)}
	e := residencyWorld(t, expeditionLibrary(t), layout)
	input := netcode.TickInput{
		Seats:   []netcode.SeatChange{{Actor: 7, Join: true}},
		Players: []netcode.PlayerInput{{Actor: 7, Observing: true, Move: netcode.Direction{X: 1}}},
	}
	for range 9 {
		frame := residencyStep(t, e, input)
		input.Seats = nil
		if position := residencyActor(t, frame, 7).X; position >= 1_000 || e.last.npcCount != 0 || e.last.npcSteps != 0 {
			t.Fatalf("a blocked crossing left the local area or woke the far guard: x=%d actors=%d steps=%d",
				position, e.last.npcCount, e.last.npcSteps)
		}
	}
}

func TestExpeditionReopensWithoutCompletedCriticalGuard(t *testing.T) {
	layout := residencyLayout(0)
	layout.Guards = append(layout.Guards, exploration.Point{X: 1_220, Z: 850})
	layout.Drop = &exploration.Drop{Item: "ore", Quantity: 1, Experience: 1}
	layout.CriticalEncounters = []exploration.CriticalEncounter{{Key: "warden", Guard: 1}}
	lib := expeditionLibrary(t)
	const player netcode.ActorID = 7
	run := func(state *netcode.WorldStateInput) netcode.Frame {
		t.Helper()
		return residencyStep(t, residencyWorld(t, lib, layout), netcode.TickInput{
			WorldState: state,
			Seats:      []netcode.SeatChange{{Actor: player, Join: true}},
			Players:    []netcode.PlayerInput{{Actor: player, Observing: true}},
		})
	}
	public := run(nil)
	residencyActor(t, public, ArenaNPC)
	residencyActor(t, public, ArenaNPC+1)
	private := run(&netcode.WorldStateInput{Revision: 2, Data: []byte(`{"completed_encounters":{"residency":["warden"]}}`)})
	residencyActor(t, private, ArenaNPC+1)
	if slices.ContainsFunc(private.Actors, func(actor netcode.ActorState) bool { return actor.ID == ArenaNPC }) {
		t.Fatal("replacement room spawned a completed encounter")
	}
	active := residencyWorld(t, lib, layout)
	input := netcode.TickInput{Seats: []netcode.SeatChange{{Actor: player, Join: true}},
		Players:    []netcode.PlayerInput{{Actor: player, Observing: true}},
		WorldState: &netcode.WorldStateInput{Revision: 1, Data: []byte(`{}`)}}
	residencyActor(t, residencyStep(t, active, input), ArenaNPC)
	input.Seats = nil
	input.WorldState = &netcode.WorldStateInput{Revision: 2, Data: []byte(`{"completed_encounters":{"residency":["warden"]}}`)}
	updated := residencyStep(t, active, input)
	residencyActor(t, updated, ArenaNPC+1)
	if slices.ContainsFunc(updated.Actors, func(actor netcode.ActorState) bool { return actor.ID == ArenaNPC }) {
		t.Fatal("a live replacement did not apply the retired room's late completion")
	}
}

func TestExpeditionGuardBudgetContinuesEightSeparatedSeats(t *testing.T) {
	layout := residencyLayout(0)
	layout.Guards = nil
	layout.Drop = &exploration.Drop{Item: "ore", Quantity: 1, Experience: 1}
	layout.CriticalEncounters = []exploration.CriticalEncounter{{Key: "warden", Guard: 8}}
	seats := make([]netcode.SeatChange, 8)
	players := make([]netcode.PlayerInput, len(seats))
	for index := range seats {
		point := exploration.Point{X: 1_500 + 8_000*int32(index), Z: 500}
		layout.Guards = append(layout.Guards, exploration.Point{X: point.X + 300, Z: point.Z})
		actor := netcode.ActorID(index + 1)
		seats[index] = netcode.SeatChange{Actor: actor, Join: true,
			Initial: []byte(fmt.Sprintf(`{"spawn":{"x":%d,"z":%d}}`, point.X, point.Z))}
		players[index] = netcode.PlayerInput{Actor: actor, Observing: true}
	}
	lib := expeditionLibrary(t)
	original, resumed := residencyWorld(t, lib, layout), residencyWorld(t, lib, layout)
	config := netcode.DefaultRoomConfig()
	config.MaxPlayers, config.MaxActors = len(seats), len(seats)+1
	if err := original.ConfigureRoom(config); err == nil {
		t.Fatal("mixed guard layout accepted an actor budget with no slots for ordinary guards")
	}
	config.MaxActors++
	for _, world := range []*expedition{original, resumed} {
		if err := world.ConfigureRoom(config); err != nil {
			t.Fatal(err)
		}
	}
	first, last := ArenaNPC, ArenaNPC+netcode.ActorID(len(layout.Guards)-1)
	point := layout.Guards[0]
	firstCell := layout.InterestGrid().ChunkAt(0, point.X, point.Z)
	guardIDs := func(frame netcode.Frame) []netcode.ActorID {
		var ids []netcode.ActorID
		for _, actor := range frame.Actors {
			if actor.ID >= ArenaNPC {
				ids = append(ids, actor.ID)
			}
		}
		return ids
	}
	arrive := netcode.TickInput{Seats: seats[:7], Players: players[:7],
		ChunkChanges: []netcode.ChunkChange{{Cell: firstCell, Awake: true}}}
	before := residencyStep(t, original, arrive)
	if got := guardIDs(before); !slices.Equal(got, []netcode.ActorID{first}) {
		t.Fatalf("ordinary guards consumed the critical encounter reserve: %v", got)
	}
	before = residencyStep(t, original, netcode.TickInput{Seats: seats[7:], Players: players})
	if got := guardIDs(before); !slices.Equal(got, []netcode.ActorID{first, last}) || len(before.Actors) != config.MaxActors {
		t.Fatalf("eight seats did not keep their critical and ordinary guards: %v, %d actors", got, len(before.Actors))
	}
	if pending := len(original.residency.pendingGuards); pending != 6 {
		t.Fatalf("waiting regions: %d, want 6", pending)
	}
	image, err := original.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	if err := resumed.RestoreReplayState(image); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		input := netcode.TickInput{Players: players}
		before = residencyStep(t, original, input)
		after := residencyStep(t, resumed, input)
		if !reflect.DeepEqual(before, after) || !slices.Equal(guardIDs(after), []netcode.ActorID{first, last}) {
			t.Fatal("a full budget churned active guards or changed after takeover")
		}
	}
	leave := netcode.TickInput{Seats: []netcode.SeatChange{{Actor: seats[0].Actor}}, Players: players[1:]}
	before = residencyStep(t, original, leave)
	after := residencyStep(t, resumed, leave)
	if !reflect.DeepEqual(before, after) || !slices.Equal(guardIDs(after), []netcode.ActorID{first, last}) {
		t.Fatal("the observer grace did not retain the current guard")
	}
	expire := netcode.TickInput{Players: players[1:], ChunkChanges: []netcode.ChunkChange{{Cell: firstCell}}}
	before = residencyStep(t, original, expire)
	after = residencyStep(t, resumed, expire)
	if !reflect.DeepEqual(before, after) || !slices.Equal(guardIDs(after), []netcode.ActorID{first + 1, last}) {
		t.Fatal("a waiting guard did not get the slot on both authorities")
	}
}

func TestExpeditionColdAuthoredCatalogDoesNotIncreaseNativeWorkingSet(t *testing.T) {
	lib := expeditionLibrary(t)
	const player netcode.ActorID = 7
	type tickSample struct {
		x, z, guardX, guardZ int32
		aiSteps              uint32
		resident             expeditionResidencyStats
	}
	run := func(cold int) []tickSample {
		e := residencyWorld(t, lib, residencyLayout(cold))
		input := netcode.TickInput{
			Seats:   []netcode.SeatChange{{Actor: player, Join: true}},
			Players: []netcode.PlayerInput{{Actor: player, Observing: true}},
		}
		samples := make([]tickSample, 64)
		for tick := range samples {
			// Repeated movement passes the cell boundary and clips at the same
			// thin blocker every round before turning back to the west.
			direction := int32(1)
			if tick%8 >= 4 {
				direction = -1
			}
			input.Players[0].Move = netcode.Direction{X: direction}
			frame := residencyStep(t, e, input)
			input.Seats = nil
			self := residencyActor(t, frame, player)
			guard := residencyActor(t, frame, ArenaNPC)
			samples[tick] = tickSample{self.X, self.Z, guard.X, guard.Z, e.last.npcSteps, e.residency.status}
		}
		return samples
	}
	small := run(1)
	large := run(2_000)
	if !slices.Equal(small, large) {
		for tick, sample := range small {
			if large[tick] != sample {
				t.Fatalf("tick %d cold map changed native work or movement: 1 cold %+v, 2000 cold %+v", tick+1, sample, large[tick])
			}
		}
	}
	peakCollisionTiles, peakSimulatedCells := 0, 0
	crossed, hitWall := false, false
	for _, sample := range large {
		if sample.aiSteps != 1 || sample.resident.ActiveGuards != 1 {
			t.Fatalf("cold authored guards entered native iteration: %+v", sample)
		}
		peakCollisionTiles = max(peakCollisionTiles, sample.resident.CollisionTiles)
		peakSimulatedCells = max(peakSimulatedCells, sample.resident.SimulatedCells)
		crossed = crossed || sample.x >= 1_000
		hitWall = hitWall || sample.x == 1_049
	}
	if !crossed || !hitWall || peakCollisionTiles > 15 {
		t.Fatalf("the comparison did not move across a live seam into streamed collision: crossed %t, wall %t, peak tiles %d",
			crossed, hitWall, peakCollisionTiles)
	}
	t.Logf("1 and 2000 additional cold spawns and blockers gave identical movement and residency for 64 ticks; native AI steps 1/tick, active guards 1, peak simulated cells %d, peak collision tiles %d",
		peakSimulatedCells, peakCollisionTiles)
}

func TestExpeditionSleepingGuardRestoresAuthoritativeHealthAndIdentity(t *testing.T) {
	e := residencyWorld(t, expeditionLibrary(t), residencyLayout(1))
	const player netcode.ActorID = 7
	enter := netcode.TickInput{
		Seats:   []netcode.SeatChange{{Actor: player, Join: true}},
		Players: []netcode.PlayerInput{{Actor: player, Observing: true}},
	}
	leave := netcode.TickInput{Seats: []netcode.SeatChange{{Actor: player}}}
	frame := residencyStep(t, e, enter)
	intact := combat.ReadView(residencyActor(t, frame, ArenaNPC)).GetHealth()
	if intact < 2 || e.last.npcCount != 1 || e.last.npcSteps != 1 {
		t.Fatalf("observer did not instantiate its guard: hp %d, active %d, steps %d", intact, e.last.npcCount, e.last.npcSteps)
	}
	if status := e.lib.damageExpeditionNPC(e.handle, 0, e.npcs[0].code, 1); status != 0 {
		t.Fatalf("native damage failed: %d", status)
	}
	residencyStep(t, e, netcode.TickInput{Players: enter.Players})
	frame = residencyStep(t, e, leave)
	if len(frame.Actors) != 0 || e.last.npcCount != 0 || e.last.npcSteps != 0 {
		t.Fatalf("a guard stayed active without observers: actors %+v, native steps %d", frame.Actors, e.last.npcSteps)
	}
	for range 4 {
		residencyStep(t, e, netcode.TickInput{})
	}
	if e.residency.status.CollisionTiles != 0 || e.last.npcSteps != 0 {
		t.Fatalf("the cold room retained collision or ran AI: %+v, native steps %d", e.residency.status, e.last.npcSteps)
	}
	frame = residencyStep(t, e, enter)
	wounded := residencyActor(t, frame, ArenaNPC)
	if hp := combat.ReadView(wounded).GetHealth(); hp != intact-1 || e.last.npcSteps != 1 {
		t.Fatalf("return reset the same guard's damage: hp %d, originally %d, steps %d", hp, intact, e.last.npcSteps)
	}
	if status := e.lib.damageExpeditionNPC(e.handle, 0, e.npcs[0].code, intact); status != 0 {
		t.Fatalf("native lethal damage failed: %d", status)
	}
	residencyStep(t, e, leave)
	frame = residencyStep(t, e, enter)
	if got := combat.ReadView(residencyActor(t, frame, ArenaNPC)).GetHealth(); got != 0 ||
		slices.ContainsFunc(frame.Events, func(event netcode.WorldEvent) bool { return event.Kind == ArenaDefeatedEvent }) {
		t.Fatalf("the wake created a live guard or another defeat: hp %d, events %+v", got, frame.Events)
	}
}

func TestExpeditionFarTeleportPreheatsCollisionUntilObserverLeavesTrigger(t *testing.T) {
	layout := residencyLayout(0)
	layout.Camp = exploration.Point{X: 100, Z: 500}
	grace := uint32(6)
	layout.CollisionIdleGrace = &grace
	landing := residencyRect(22_050, 18_050, 22_090, 18_090)
	layout.CollisionTransitions = []exploration.CollisionTransition{
		{From: 0, To: 0, Kind: "teleport", Activation: residencyRect(480, 450, 520, 550),
			Landing: landing, PrefetchDistance: 20},
	}
	layout.Guards = append(layout.Guards, exploration.Point{X: 22_300, Z: 18_300})
	layout.Blockers = append(layout.Blockers, residencyRect(22_500, 18_200, 22_550, 18_260))
	e := residencyWorld(t, expeditionLibrary(t), layout)
	far := exploration.CollisionTile{Cell: e.RecordGrid().ChunkAt(0, landing.Min.X, landing.Min.Z)}
	const player netcode.ActorID = 7
	input := netcode.TickInput{
		Seats:   []netcode.SeatChange{{Actor: player, Join: true}},
		Players: []netcode.PlayerInput{{Actor: player, Observing: true}},
	}
	residencyStep(t, e, input)
	input.Seats = nil
	if tier := e.residency.demand.Tier(far); tier != 0 {
		t.Fatalf("distant landing was preheated before approaching its trigger: %d", tier)
	}
	input.Players[0].Move = netcode.Direction{X: 1}
	for range 5 {
		residencyStep(t, e, input)
	}
	if tier := e.residency.demand.Tier(far); tier != exploration.CollisionOnly ||
		len(e.residency.loaded[far]) != 1 || e.last.npcSteps != 1 || e.residency.status.ActiveGuards != 1 {
		t.Fatalf("approach did not warm only the destination collision: tier %d, blocks %d, AI steps %d, stats %+v",
			tier, len(e.residency.loaded[far]), e.last.npcSteps, e.residency.status)
	}
	input.Players[0].Move.X = -1
	for range 5 {
		residencyStep(t, e, input)
	}
	if tier := e.residency.demand.Tier(far); tier != exploration.CollisionOnly {
		t.Fatalf("collision hold should outlive observer grace: tier %d", tier)
	}
	for range 5 {
		residencyStep(t, e, input)
	}
	if tier := e.residency.demand.Tier(far); tier != 0 || len(e.residency.loaded[far]) != 0 {
		t.Fatalf("the destination did not cool after leaving approach range: tier %d, blocks %d", tier, len(e.residency.loaded[far]))
	}
}

func TestExpeditionVerticalPreheatKeepsSurfaceCollisionSeparate(t *testing.T) {
	layout := residencyLayout(0)
	layout.Camp = exploration.Point{X: 200, Z: 500}
	surface := residencyRect(100, 300, 800, 800)
	above := residencyRect(230, 470, 400, 530)
	layout.CollisionLayers = []exploration.CollisionLayer{
		{CollisionLayerInfo: exploration.CollisionLayerInfo{ID: 1, Height: 400, Bounds: surface}, Blockers: []exploration.Rect{above}},
		{CollisionLayerInfo: exploration.CollisionLayerInfo{ID: 2, Height: 800, Bounds: surface}, Blockers: []exploration.Rect{above}},
	}
	layout.CollisionTransitions = []exploration.CollisionTransition{
		{To: 1, Kind: "elevator", Activation: residencyRect(170, 470, 280, 530), Landing: surface,
			HeightBand: &exploration.HeightBand{Min: 0, Max: 100}},
		{To: 2, Kind: "elevator", Activation: residencyRect(170, 470, 280, 530), Landing: surface,
			HeightBand: &exploration.HeightBand{Min: 350, Max: 500}},
	}
	e := residencyWorld(t, expeditionLibrary(t), layout)
	input := netcode.TickInput{
		Seats:   []netcode.SeatChange{{Actor: 7, Join: true}},
		Players: []netcode.PlayerInput{{Actor: 7, Observing: true, Move: netcode.Direction{X: 1}}},
	}
	frame := residencyStep(t, e, input)
	cell := e.RecordGrid().ChunkAt(0, 200, 500)
	lower := exploration.CollisionTile{Cell: cell, Layer: 1}
	upper := exploration.CollisionTile{Cell: cell, Layer: 2}
	if e.residency.demand.Tier(lower) != exploration.CollisionOnly || len(e.residency.loaded[lower]) != 1 ||
		e.residency.demand.Tier(upper) != 0 {
		t.Fatalf("ground-level focus acquired the wrong surface: lower %+v, upper %+v", e.residency.loaded[lower], e.residency.loaded[upper])
	}
	if actor := residencyActor(t, frame, 7); actor.X <= above.Min.X || actor.Space != cell.Space {
		t.Fatalf("an obstacle on the preheated upper surface blocked the ground actor: %+v", actor)
	}
}

func BenchmarkExpeditionColdCatalogStep(b *testing.B) {
	dll := os.Getenv("ASTRA_NATIVE_DLL")
	if dll == "" {
		b.Skip("set ASTRA_NATIVE_DLL to measure native expedition steps")
	}
	lib, err := Load(dll)
	if err != nil {
		b.Fatal(err)
	}
	for _, count := range []int{1, 2_000} {
		b.Run(fmt.Sprintf("cold-%d", count), func(b *testing.B) {
			e := residencyWorld(b, lib, residencyLayout(count))
			const player netcode.ActorID = 7
			input := netcode.TickInput{Players: []netcode.PlayerInput{{Actor: player, Observing: true}}}
			residencyStep(b, e, netcode.TickInput{Seats: []netcode.SeatChange{{Actor: player, Join: true}}, Players: input.Players})
			b.ReportAllocs()
			for b.Loop() {
				direction := int32(1)
				if (e.tick-1)%8 >= 4 {
					direction = -1
				}
				input.Players[0].Move = netcode.Direction{X: direction}
				residencyStep(b, e, input)
			}
			b.ReportMetric(float64(e.last.npcSteps), "guard-steps/tick")
		})
	}
}
