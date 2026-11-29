package exploration

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestWorldObjectActivationKeepsOtherWorldFactsAndMapScope(t *testing.T) {
	initial := json.RawMessage(`{"completed_encounters":{"expedition":["warden"]},"objects":{"farm":["same-key"]}}`)
	updated, changed, err := ActivateWorldObject(initial, "expedition", "same-key")
	if err != nil || !changed {
		t.Fatalf("activate: %t %v", changed, err)
	}
	for _, mapKey := range []string{"expedition", "farm"} {
		keys, err := ActiveWorldObjects(updated, mapKey)
		if err != nil || !slices.Equal(keys, []string{"same-key"}) {
			t.Fatalf("%s: %v %v", mapKey, keys, err)
		}
	}
	original, err := ActiveWorldObjects(initial, "expedition")
	if err != nil || len(original) != 0 {
		t.Fatalf("activation mutated existing save bytes: %v %v", original, err)
	}
	var actual map[string]json.RawMessage
	if err := json.Unmarshal(updated, &actual); err != nil || string(actual["completed_encounters"]) != `{"expedition":["warden"]}` {
		t.Fatalf("other world facts changed: %s %v", updated, err)
	}
	if _, changed, err := ActivateWorldObject(updated, "expedition", "same-key"); changed || err != nil {
		t.Fatalf("cannot activate a second time: %t %v", changed, err)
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
	grid.MaxRecords = MaxRoomProjectiles + 2 // Enough for two old object records, smaller than two expanded graphs.
	layout.RecordGrid = &grid
	if err := layout.Validate(); err == nil || !strings.Contains(err.Error(), "regional graph and portal footprint") {
		t.Fatalf("expected compile-time graph footprint error, got %v", err)
	}
}
