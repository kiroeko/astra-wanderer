//go:build amd64 && (windows || (linux && cgo))

package native

import (
	"encoding/json"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestExpeditionWorldObjectProjectionUsesPersistedStateAndAOI(t *testing.T) {
	layouts, err := exploration.Load("")
	if err != nil {
		t.Fatal(err)
	}
	layout := &layouts[0]
	catalog, err := layout.CollisionCatalog()
	if err != nil {
		t.Fatal(err)
	}
	cell := layout.InterestGrid().ChunkAt(0, 0, 0)
	nearby := map[netcode.ChunkID]struct{}{cell: {}}
	var projection expeditionWorldObjects
	step := func(state *netcode.WorldStateInput, cells map[netcode.ChunkID]struct{}) []netcode.RegionChange {
		t.Helper()
		changes, err := projection.step(layout, catalog, state, cells)
		if err != nil {
			t.Fatal(err)
		}
		return changes
	}
	requireView := func(changes []netcode.RegionChange, active bool) {
		t.Helper()
		if len(changes) != 1 || changes[0].Remove || changes[0].Record.Collection != exploration.WorldObjectCollection ||
			changes[0].Record.ID != "survey-beacon" || changes[0].X != 0 || changes[0].Z != 0 {
			t.Fatalf("expected one AOI object record, got %+v", changes)
		}
		var object struct {
			Active bool `json:"active"`
		}
		if err := json.Unmarshal(changes[0].Record.Data, &object); err != nil || object.Active != active {
			t.Fatalf("expected active=%t: %s %v", active, changes[0].Record.Data, err)
		}
	}
	if changes := step(nil, nearby); len(changes) > 0 {
		t.Fatalf("public expedition projected a personal object: %+v", changes)
	}
	requireView(step(&netcode.WorldStateInput{Revision: 1, Data: []byte(`{}`)}, nearby), false)
	loaded := &netcode.WorldStateInput{Revision: 2, Data: []byte(`{"objects":{"expedition":["survey-beacon"]}}`)}
	requireView(step(loaded, nearby), true)
	if changes := step(nil, nearby); len(changes) > 0 {
		t.Fatalf("steady state emitted redundant changes: %+v", changes)
	}
	if changes := step(nil, nil); len(changes) != 1 || !changes[0].Remove {
		t.Fatalf("AOI departure did not remove the object: %+v", changes)
	}
	requireView(step(nil, nearby), true)
	projection = expeditionWorldObjects{}
	requireView(step(loaded, nearby), true)
}
