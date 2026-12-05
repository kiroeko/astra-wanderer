package exploration

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestWorldObjectCatalogLoadsThousandsOfMechanismsAcrossMaps(t *testing.T) {
	main := Layout{Key: "expedition", Name: "Open world", Capacity: 8, DetectionRange: 100,
		Bounds:  Rect{Min: Point{X: -4000, Z: -4000}, Max: Point{X: 300000, Z: 410000}},
		Portals: []Portal{{Key: "annex-door", Name: "Annex", Destination: "annex", Radius: 400}},
	}
	annex := main
	annex.Key, annex.Parent, annex.Name = "annex", main.Key, "Annex"
	annex.Portals = []Portal{{Key: "world-door", Name: "Open world", Destination: main.Key, Radius: 400}}
	for i := range 3_200 {
		main.WorldObjects = append(main.WorldObjects, WorldObject{Key: fmt.Sprintf("region-mechanism-%05d", i), Name: "Mechanism",
			Position: Point{X: 40_000 + int32(i%40)*4_200, Z: 30_000 + int32(i/40)*4_200}, Radius: 200})
	}
	annex.WorldObjects = []WorldObject{{Key: main.WorldObjects[0].Key, Name: "Annex mechanism", Position: Point{X: 500}, Radius: 200}}
	encoded, err := json.Marshal(struct {
		Version int      `json:"format_version"`
		Maps    []Layout `json:"maps"`
	}{1, []Layout{main, annex}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "maps.json")
	if err := os.WriteFile(path, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	layouts, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(layouts) != 2 || len(layouts[0].WorldObjects) != 3_200 || len(layouts[1].WorldObjects) != 1 {
		t.Fatalf("map catalogue lost authored mechanisms: %d maps", len(layouts))
	}
}

func TestWorldObjectProjectionKeepsOtherWorldFacts(t *testing.T) {
	layout := Layout{Key: "expedition", WorldObjects: []WorldObject{{Key: "same-key"}, {Key: "other"}}}
	initial := json.RawMessage(`{"completed_encounters":{"expedition":["warden"]}}`)
	updated, err := layout.ProjectMechanisms(initial, map[string]bool{"same-key": true, "unknown": true})
	if err != nil {
		t.Fatal(err)
	}
	active, err := layout.OpenMechanisms(updated)
	if err != nil || len(active) != 1 || !active["same-key"] {
		t.Fatalf("invalid active set: %+v (%v)", active, err)
	}
	original, err := layout.OpenMechanisms(initial)
	if err != nil || len(original) != 0 {
		t.Fatalf("activation mutated existing save bytes: %v %v", original, err)
	}
	var actual map[string]json.RawMessage
	if err := json.Unmarshal(updated, &actual); err != nil || string(actual["completed_encounters"]) != `{"expedition":["warden"]}` {
		t.Fatalf("other world facts changed: %s %v", updated, err)
	}
	if _, err := layout.OpenMechanisms([]byte(`{"mechanisms":"/w=="}`)); err == nil {
		t.Fatal("malformed bitmap named an object outside the map")
	}
}

func TestWorldObjectCatalogChecksAuthoredIdentityAndLocation(t *testing.T) {
	layouts, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	layout := layouts[0]
	beacon, found := layout.WorldObject("survey-beacon")
	if !found || beacon.Position != layout.Camp {
		t.Fatalf("camp beacon not available: %+v", beacon)
	}
	layout.WorldObjects = []WorldObject{beacon, beacon}
	if err := layout.Validate(); err == nil {
		t.Fatal("duplicate world object was accepted")
	}
	beacon.Position.X = layout.Bounds.Max.X + 1
	layout.WorldObjects = []WorldObject{beacon}
	if err := layout.Validate(); err == nil {
		t.Fatal("unreachable world object was accepted")
	}
}

func TestWorldObjectCatalogKeepsCompactIDsStableAndValidatesExpandedRecords(t *testing.T) {
	layouts, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	layout := layouts[0]
	beacon := layout.WorldObjects[0]
	newObject := beacon
	newObject.Key = strings.Repeat("z", 64)
	layout.Portals = nil
	layout.CollectionNodes = nil // This synthetic layout replaces the authored mechanisms.
	layout.WorldObjects = []WorldObject{newObject, beacon}
	catalog, err := layout.compileCollision()
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(layout.WorldObjects)
	reordered, err := layout.compileCollision()
	if err != nil {
		t.Fatal(err)
	}
	id := catalog.WorldObjectGraphID(newObject.Key)
	if id == "" || id == catalog.WorldObjectGraphID(beacon.Key) || id != reordered.WorldObjectGraphID(newObject.Key) ||
		!strings.HasPrefix(id, "m") || len(id)*2+len(".active") >= 48 {
		t.Fatalf("unstable or oversized compact mechanism ID %q", id)
	}
	grid := layout.InterestGrid()
	grid.MaxRecords = int32(layout.ProjectileSkills().ProjectileCapacity(layout.Capacity) + 2)
	layout.RecordGrid = &grid
	if err := layout.Validate(); err == nil || !strings.Contains(err.Error(), "regional graph and portal footprint") {
		t.Fatalf("expected compile-time graph footprint error, got %v", err)
	}
}
