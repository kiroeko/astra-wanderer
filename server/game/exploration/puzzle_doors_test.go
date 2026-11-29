package exploration

import (
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestPuzzleDoorGeometrySpansAllCellsAndIsScopedToWorld(t *testing.T) {
	layout := Layout{Key: "probe", Name: "Probe", Bounds: Rect{Min: Point{X: -1000, Z: -1000}, Max: Point{X: 8000, Z: 1000}},
		Capacity: 2, DetectionRange: 100, Guards: []Point{{X: 3000}},
		RecordGrid: &netcode.RecordGrid{CellSize: 1000, Radius: 1},
		Blockers:   []Rect{{Min: Point{X: 2400, Z: 200}, Max: Point{X: 2410, Z: 900}}},
		WorldObjects: []WorldObject{{Key: "gate", Name: "Gate", Position: Point{X: 6000}, Radius: 100,
			OpensDoor: &Rect{Min: Point{X: 990, Z: -80}, Max: Point{X: 1001, Z: 80}}}},
	}
	catalog, err := layout.compileCollision()
	if err != nil {
		t.Fatal(err)
	}
	layout.collision = catalog
	from, to := Point{X: 850}, Point{X: 1120}
	open := map[string]bool{"gate": true}
	if catalog.InteractionSegmentClear(from, to, nil) || !catalog.InteractionSegmentClear(from, to, open) ||
		catalog.InteractionSegmentClear(Point{X: 2380, Z: 250}, Point{X: 2470, Z: 250}, open) {
		t.Fatal("door or permanent wall reachability differs from authored state")
	}
	view, err := layout.View()
	if err != nil || !view.PuzzleDoors {
		t.Fatalf("no puzzle metadata: %+v, %v", view, err)
	}
	var cells []netcode.ChunkID
	for _, change := range catalog.AppendDoorChanges(nil, "gate", true) {
		cell := catalog.grid.ChunkAt(0, change.X, change.Z)
		cells = append(cells, cell)
		page, ok := layout.GroundCollision(view.Revision, cell.X, cell.Z, 0)
		if !ok || string(change.Record.Data) != "gate" || len(page.Blockers) != 1 || page.Blockers[0].Mechanism != "gate" {
			t.Fatalf("cell did not receive matching immutable geometry and open state: %+v, %+v", change, page)
		}
	}
	if len(cells) != 4 || !slices.Contains(cells, netcode.ChunkID{X: 1, Z: 0}) || !slices.Contains(cells, netcode.ChunkID{X: 0, Z: -1}) {
		t.Fatalf("door state was not projected across every touched cell: %+v", cells)
	}
	layout.WorldObjects = nil
	layout.CollectionNodes = []CollectionNode{{Key: "chest", Name: "Chest", Kind: CollectionChest, Position: Point{X: 1120}, Radius: 100,
		RequiresMechanism: "gate", Reward: Drop{Item: "reward", Quantity: 1}}}
	if err := layout.Validate(); err == nil {
		t.Fatal("a chest with a missing switch was accepted")
	}
}
