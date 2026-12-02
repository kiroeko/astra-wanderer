package exploration

import (
	"reflect"
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestSpatialInterestRefinesGridCandidates(t *testing.T) {
	layout := Layout{RecordGrid: &netcode.RecordGrid{CellSize: 8_000}, Spatial: &spatial.Definition{
		Network: spatial.Reach{Horizontal: 11_000, Below: 3_000, Above: 6_500},
	}}
	grid := layout.InterestGrid()
	watcher := netcode.ActorState{X: -100, Z: -100}
	neighbor := netcode.ActorState{X: 8_000, Z: -100, Y: 6_500}
	if grid.Radius != 2 || !grid.InView(watcher, neighbor.Space, neighbor.X, neighbor.Z) ||
		!layout.SpatialActorsVisible(watcher, neighbor) {
		t.Fatal("a nearby actor across two grid seams must remain a candidate and be visible")
	}
	for _, hidden := range []netcode.ActorState{
		{X: 8_000, Z: 8_000},
		{X: 8_000, Z: -100, Y: -3_001},
		{X: 8_000, Z: -100, Y: 6_501},
		{X: -100, Z: -100, Space: 1},
	} {
		if layout.SpatialActorsVisible(watcher, hidden) {
			t.Fatalf("expected actor outside the exact interest volume or space to be excluded: %+v", hidden)
		}
	}
}

func TestSpatialSceneIndexUsesOnlyTerrainRules(t *testing.T) {
	layouts, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(layouts, func(layout Layout) bool { return layout.Key == "skyway" })
	if i < 0 {
		t.Fatal("missing Skyway layout")
	}
	layout := layouts[i]
	before, ok := layout.SceneIndex(layout.spatialRevision)
	if !ok || len(before.PrefetchLinks) != 2 || len(before.PrefetchLinks[0].Targets) != 1 ||
		before.PrefetchLinks[0].Targets[0] != "cave" || len(before.Areas) != 1 || before.Areas[0].ID != "shaft-view" {
		t.Fatalf("unexpected terrain catalog: %+v", before)
	}
	changed := *layout.Spatial
	changed.Simulation.Regions = nil
	changed.Simulation.Areas = nil
	changed.Simulation.PrewarmLinks = nil
	changed.Simulation.Residency.ActiveGraceMS = 3000
	layout.Spatial = &changed
	if err := layout.PrepareSpatial(); err != nil {
		t.Fatal(err)
	}
	after, ok := layout.SceneIndex(layout.spatialRevision)
	if !ok {
		t.Fatal("missing scene index after changing simulation regions")
	}
	before.Revision, after.Revision = "", ""
	if !reflect.DeepEqual(before, after) {
		t.Fatal("changing simulation data changed the scene loading rules")
	}
}
