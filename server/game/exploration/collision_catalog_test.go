package exploration

import (
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func catalogRect(x, z, lastX, lastZ int32) Rect {
	return Rect{Min: Point{X: x, Z: z}, Max: Point{X: lastX, Z: lastZ}}
}

func catalogLayout() Layout {
	return Layout{Key: "test-forest", Name: "Test forest", Capacity: 8, Bounds: catalogRect(-50_000, -50_000, 50_000, 50_000),
		Camp: Point{X: -100, Z: -100}, Guards: []Point{{X: -200, Z: -200}},
		DetectionRange: 500, RecordGrid: &netcode.RecordGrid{CellSize: 1_000, Radius: 1}}
}

func TestCollisionCatalogUsesSignedCellsAndDeduplicatesSpanningBlockers(t *testing.T) {
	layout := catalogLayout()
	span := catalogRect(-100, -10, 10, 10)
	westOnly := catalogRect(-200, -100, -120, -80)
	layout.Blockers = []Rect{span, westOnly}
	catalog, err := layout.CollisionCatalog()
	if err != nil {
		t.Fatal(err)
	}
	west := catalog.Grid().ChunkAt(0, -1, -1)
	east := catalog.Grid().ChunkAt(0, 0, 0)
	if west != (netcode.ChunkID{X: -1, Z: -1}) || east != (netcode.ChunkID{}) {
		t.Fatalf("unexpected signed cells %+v and %+v", west, east)
	}
	westTile := CollisionTile{Cell: west}
	eastTile := CollisionTile{Cell: east}
	if got := catalog.Blockers(westTile); !slices.Equal(got, []CollisionBlocker{{ID: 1, Bounds: span}, {ID: 2, Bounds: westOnly}}) {
		t.Fatalf("west tile missed an overlapping shape: %+v", got)
	}
	if got := catalog.Blockers(eastTile); !slices.Equal(got, []CollisionBlocker{{ID: 1, Bounds: span}}) {
		t.Fatalf("east tile missed the spanning shape: %+v", got)
	}
	if got := catalog.RectsForCells([]netcode.ChunkID{east, west, east}, 0); !slices.Equal(got, []Rect{span, westOnly}) {
		t.Fatalf("collision materialization lost author order or repeated the same shape: %+v", got)
	}
	catalog.Blockers(westTile)[0] = CollisionBlocker{}
	catalog.Guards(west)[0] = GuardSpawn{}
	catalog.Layers()[0] = CollisionLayerInfo{}
	if catalog.Blockers(westTile)[0].ID != 1 || catalog.Guards(west)[0].ID != 1 || catalog.Layers()[0].Bounds != layout.Bounds {
		t.Fatal("a returned tile, layer or spawn slice mutated the shared catalog")
	}
	if catalog.Walkable(0, Point{X: 0, Z: -6}) || catalog.Walkable(0, Point{X: -1, Z: 0}) ||
		!catalog.HasTile(CollisionTile{Cell: netcode.ChunkID{X: 1, Z: 1}}) ||
		catalog.HasTile(CollisionTile{Cell: netcode.ChunkID{Space: 1}}) {
		t.Fatal("signed boundaries, solid geometry, usable empty cells or space isolation are inconsistent")
	}
}

func TestCollisionCatalogVerticalRequestsFollowHeightProximityAndTier(t *testing.T) {
	layout := catalogLayout()
	bridgeBounds := catalogRect(200, 200, 1_650, 1_650)
	layout.CollisionLayers = []CollisionLayer{
		{CollisionLayerInfo: CollisionLayerInfo{ID: 2, Height: 1_200, Bounds: bridgeBounds},
			Blockers: []Rect{catalogRect(300, 300, 320, 340)}},
		{CollisionLayerInfo: CollisionLayerInfo{ID: 3, Height: 2_400, Bounds: bridgeBounds}},
	}
	ramp := CollisionTransition{From: 0, To: 2, Kind: "ramp", Activation: catalogRect(300, 300, 360, 360),
		Landing: catalogRect(320, 320, 370, 370), PrefetchDistance: 80}
	lift := ramp
	lift.Kind = "elevator"
	lift.HeightBand = &HeightBand{Min: 200, Max: 350}
	lift.Residency = "simulation"
	jump := ramp
	jump.From, jump.To, jump.Kind = 2, 3, "jump"
	fall := ramp
	fall.From, fall.To, fall.Kind = 2, 0, "fall"
	layout.CollisionTransitions = []CollisionTransition{lift, ramp, jump, fall}
	catalog, err := layout.CollisionCatalog()
	if err != nil {
		t.Fatal(err)
	}
	pointUnderBridge := Point{X: 310, Z: 310}
	if !catalog.Walkable(0, pointUnderBridge) || catalog.Walkable(2, pointUnderBridge) {
		t.Fatal("geometry on the upper surface affected lower-surface collision")
	}
	lower := CollisionTile{Cell: catalog.Grid().ChunkAt(0, 325, 325)}
	upper := CollisionTile{Cell: lower.Cell, Layer: 2}
	nextStory := CollisionTile{Cell: lower.Cell, Layer: 3}
	if !catalog.HasTile(lower) || !catalog.HasTile(upper) || !catalog.HasTile(nextStory) {
		t.Fatal("co-visible floors cannot be individually loaded")
	}
	for _, check := range []struct {
		name     string
		query    CollisionPrefetch
		requests []CollisionTileRequest
	}{
		{"approach", CollisionPrefetch{Envelope: catalogRect(238, 240, 242, 245), Residency: ActiveSimulation},
			[]CollisionTileRequest{{lower, ActiveSimulation}, {upper, CollisionOnly}}},
		{"reach authority height", CollisionPrefetch{Envelope: catalogRect(238, 240, 242, 245), Height: HeightBand{175, 203}, Residency: ActiveSimulation},
			[]CollisionTileRequest{{lower, ActiveSimulation}, {upper, ActiveSimulation}}},
		{"leave height band", CollisionPrefetch{Envelope: catalogRect(238, 240, 242, 245), Height: HeightBand{355, 360}, Residency: ActiveSimulation},
			[]CollisionTileRequest{{lower, ActiveSimulation}, {upper, CollisionOnly}}},
		{"leave trigger in same chunk", CollisionPrefetch{Envelope: catalogRect(120, 120, 126, 130), Height: HeightBand{203, 204}},
			[]CollisionTileRequest{{lower, CollisionOnly}}},
		{"result traffic leaves terrain cold", CollisionPrefetch{Envelope: catalogRect(238, 240, 242, 245), Height: HeightBand{203, 204}, Residency: ResultOnly},
			[]CollisionTileRequest{{lower, ResultOnly}}},
		{"upper entry requests its own direct connections", CollisionPrefetch{Layer: 2, Envelope: catalogRect(275, 275, 282, 282), Height: HeightBand{1_180, 1_250}},
			[]CollisionTileRequest{{lower, CollisionOnly}, {upper, CollisionOnly}, {nextStory, CollisionOnly}}},
	} {
		t.Run(check.name, func(t *testing.T) {
			got, err := catalog.Prefetch(check.query)
			if err != nil || !slices.Equal(got, check.requests) {
				t.Fatalf("prefetch returned %+v, want %+v, error %v", got, check.requests, err)
			}
		})
	}
}

func TestCollisionCatalogPortalRecordsCanFollowCellResidency(t *testing.T) {
	layout := catalogLayout()
	layout.Portals = []Portal{
		{Key: "west", Name: "West", Position: Point{X: -1, Z: 250}, Arrival: Point{X: 7, Z: 8},
			Radius: 10, Destination: "secret-room"},
		{Key: "east", Name: "East", Position: Point{X: 1, Z: 250}, Radius: 10, Destination: "east-room"},
	}
	catalog, err := layout.CollisionCatalog()
	if err != nil {
		t.Fatal(err)
	}
	west := catalog.Grid().ChunkAt(0, -1, 250)
	east := catalog.Grid().ChunkAt(0, 1, 250)
	awake := catalog.PortalChanges(west, true)
	if len(awake) != 1 || awake[0].Record.ID != "0" || string(awake[0].Record.Data) !=
		`{"key":"west","name":"West","position":{"x":-1,"z":250},"radius":10}` {
		t.Fatalf("west activation exposed unexpected portal data: %+v", awake)
	}
	awake[0].Record.Data[0] = '['
	if fresh := catalog.PortalChanges(west, true); fresh[0].Record.Data[0] != '{' {
		t.Fatal("a room mutated shared portal contents")
	}
	if asleep := catalog.PortalChanges(west, false); len(asleep) != 1 || !asleep[0].Remove ||
		asleep[0].Record.ID != "0" || asleep[0].Record.Data != nil || asleep[0].X != 0 {
		t.Fatalf("portal unload lost its original record ID: %+v", asleep)
	}
	if unseen := catalog.PortalChanges(east, true); len(unseen) != 1 || unseen[0].Record.ID != "1" {
		t.Fatalf("cell-local activation included an unrelated portal: %+v", unseen)
	}
}

func TestCollisionCatalogPrefetchesOnlyNearAndDistantTeleportEndpoints(t *testing.T) {
	layout := catalogLayout()
	layout.CollisionTransitions = []CollisionTransition{{From: 0, To: 0, Kind: "teleport",
		Activation: catalogRect(100, 100, 150, 150), Landing: catalogRect(22_050, -18_051, 22_099, -18_001),
		PrefetchDistance: 45}}
	catalog, err := layout.CollisionCatalog()
	if err != nil {
		t.Fatal(err)
	}
	got, err := catalog.Prefetch(CollisionPrefetch{Envelope: catalogRect(60, 62, 66, 68), Residency: ActiveSimulation})
	want := []CollisionTileRequest{
		{Tile: CollisionTile{}, Residency: ActiveSimulation},
		{Tile: CollisionTile{Cell: netcode.ChunkID{X: 22, Z: -19}}, Residency: CollisionOnly},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("near teleport must request only origin and landing, got %+v, error %v", got, err)
	}
	got, err = catalog.Prefetch(CollisionPrefetch{Envelope: catalogRect(10, 10, 20, 20), Residency: ActiveSimulation})
	if err != nil || !slices.Equal(got, want[:1]) {
		t.Fatalf("landing stayed requested outside trigger distance: %+v, %v", got, err)
	}
}

func TestCollisionCatalogHotWorkingSetDoesNotGrowWithColdCells(t *testing.T) {
	layout := catalogLayout()
	layout.Blockers = []Rect{catalogRect(-320, -350, -300, -320)}
	near := netcode.ChunkID{X: -1, Z: -1}
	small, err := layout.CollisionCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2_000 {
		x, z := int32(3_000+(i%45)*1_000), int32(3_000+(i/45)*1_000)
		layout.Blockers = append(layout.Blockers, catalogRect(x, z, x+20, z+20))
		layout.Guards = append(layout.Guards, Point{X: x + 100, Z: z + 100})
	}
	large, err := layout.CollisionCatalog()
	if err != nil {
		t.Fatal(err)
	}
	targets := []netcode.ChunkID{near}
	if !slices.Equal(small.RectsForCells(targets, 0), large.RectsForCells(targets, 0)) ||
		!slices.Equal(small.Guards(near), large.Guards(near)) {
		t.Fatal("cold authored data changed the resident collision or guard set")
	}
	var visits int
	large.ForEachBlocker(CollisionTile{Cell: near}, func(CollisionBlocker) bool {
		visits++
		return true
	})
	large.ForEachGuard(near, func(GuardSpawn) { visits++ })
	if visits != 2 {
		t.Fatalf("one hot cell visited %d candidates instead of its blocker and guard", visits)
	}
}

func TestCollisionCatalogRejectsInvalidTransitionsAndUnboundedIndexes(t *testing.T) {
	layout := catalogLayout()
	layout.CollisionLayers = []CollisionLayer{{CollisionLayerInfo: CollisionLayerInfo{ID: 1, Height: 1_000,
		Bounds: catalogRect(0, 0, 5_000, 5_000)}}}
	transition := CollisionTransition{From: 0, To: 1, Kind: "ramp", Activation: catalogRect(100, 100, 150, 150),
		Landing: catalogRect(100, 100, 150, 150)}
	for _, alter := range []func(*CollisionTransition){
		func(t *CollisionTransition) { t.To = 999 },
		func(t *CollisionTransition) { t.To = 0 },
		func(t *CollisionTransition) { t.Kind = "fall" },
		func(t *CollisionTransition) { t.Residency = "every-floor" },
		func(t *CollisionTransition) { t.HeightBand = &HeightBand{Min: 2, Max: 1} },
		func(t *CollisionTransition) { t.Landing = catalogRect(5_000, 5_000, 5_050, 5_050) },
	} {
		bad := transition
		alter(&bad)
		layout.CollisionTransitions = []CollisionTransition{bad}
		if _, err := layout.CollisionCatalog(); err == nil {
			t.Fatalf("accepted invalid transition %+v", bad)
		}
	}
	layout.CollisionTransitions = nil
	layout.RecordGrid.CellSize = 1
	layout.Blockers = []Rect{catalogRect(10_000, 10_000, 50_000, 50_000)}
	if _, err := layout.CollisionCatalog(); err == nil {
		t.Fatal("accepted a dense authored obstacle expansion beyond the collision index budget")
	}
}
