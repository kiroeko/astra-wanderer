package exploration

import (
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
