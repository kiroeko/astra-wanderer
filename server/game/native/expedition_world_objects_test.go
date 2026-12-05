//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func projectedMechanism(t *testing.T, layout exploration.Layout, key string) []byte {
	t.Helper()
	data, err := layout.ProjectMechanisms([]byte(`{}`), map[string]bool{key: true})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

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
		dirty, _, err := projection.applyState(layout, catalog, state)
		if err != nil {
			t.Fatal(err)
		}
		changes, err := projection.publish(catalog, catalog, catalog.Grid(), cells, dirty)
		if err != nil {
			t.Fatal(err)
		}
		return changes
	}
	id := catalog.WorldObjectGraphID("survey-beacon")
	const graphRecords = 7 // Root marker plus six fields in the authored schema.
	requireView := func(changes []netcode.RegionChange, active, baseline bool) {
		t.Helper()
		want := 1
		if baseline {
			want = graphRecords
		}
		if len(changes) != want {
			t.Fatalf("expected %d records, got %+v", want, changes)
		}
		var found bool
		for _, change := range changes {
			if change.Remove || change.Record.Collection != exploration.WorldObjectsGraphCollection ||
				change.X != 0 || change.Z != 0 || change.Space != 0 || !strings.HasPrefix(change.Record.ID, id+"."+id) {
				t.Fatalf("expected a camp graph record, got %+v", change)
			}
			if change.Record.ID == id+"."+id+".active" && string(change.Record.Data) == strconv.FormatBool(active) {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected active=%t: %+v", active, changes)
		}
	}
	if changes := step(nil, nearby); len(changes) > 0 {
		t.Fatalf("public expedition projected a personal object: %+v", changes)
	}
	requireView(step(&netcode.WorldStateInput{Revision: 1, Data: []byte(`{}`)}, nearby), false, true)
	loaded := &netcode.WorldStateInput{Revision: 2, Data: projectedMechanism(t, *layout, "survey-beacon")}
	requireView(step(loaded, nearby), true, false)
	if changes := step(nil, nearby); len(changes) > 0 {
		t.Fatalf("steady state emitted redundant changes: %+v", changes)
	}
	if changes := step(nil, nil); len(changes) != graphRecords || len(projection.resident) != 0 {
		t.Fatalf("AOI departure did not remove the object: %+v", changes)
	} else {
		for _, change := range changes {
			if !change.Remove {
				t.Fatalf("AOI departure incorrectly upserted %+v", change)
			}
		}
	}
	requireView(step(nil, nearby), true, true)
	projection = expeditionWorldObjects{}
	requireView(step(loaded, nearby), true, true)
}

func TestExpeditionWorldObjectGraphDrainsWholeRootsInDenseCells(t *testing.T) {
	const hotCount, coldCount = 180, 350
	grid := netcode.RecordGrid{CellSize: 4000, Radius: 1}
	layout := &exploration.Layout{
		Key: "mechanism-probe", Name: "Mechanism probe", Capacity: 2, RecordGrid: &grid, DetectionRange: 300,
		Bounds: exploration.Rect{Min: exploration.Point{X: -4000, Z: -2000}, Max: exploration.Point{X: 24000, Z: 2000}},
		Guards: []exploration.Point{{X: 22000}},
	}
	for i := range hotCount + coldCount {
		x := int32(100)
		if i >= hotCount {
			x = 20000
		}
		layout.WorldObjects = append(layout.WorldObjects, exploration.WorldObject{
			Key: fmt.Sprintf("mechanism-%04d", i), Name: strings.Repeat("森", 32), Position: exploration.Point{X: x}, Radius: 100,
		})
	}
	catalog, err := layout.CollisionCatalog()
	if err != nil {
		t.Fatal(err)
	}
	activeKey := layout.WorldObjects[hotCount-1].Key
	state := &netcode.WorldStateInput{Revision: 1, Data: []byte(`{}`)}
	nearby := map[netcode.ChunkID]struct{}{grid.ChunkAt(0, 100, 0): {}}
	var projection expeditionWorldObjects
	var peak netcode.RegionUpdateCost
	publicationTicks := 0
	step := func(state *netcode.WorldStateInput, cells map[netcode.ChunkID]struct{}) []netcode.RegionChange {
		t.Helper()
		dirty, _, err := projection.applyState(layout, catalog, state)
		if err != nil {
			t.Fatal(err)
		}
		changes, err := projection.publish(catalog, catalog, catalog.Grid(), cells, dirty)
		if err != nil {
			t.Fatal(err)
		}
		cost := netcode.MeasureRegionUpdate(changes)
		if cost.Records > exploration.WorldObjectRecordsPerTick || cost.Bytes > exploration.WorldObjectBytesPerTick {
			t.Fatalf("graph publication exceeded its tick budget: %+v", cost)
		}
		if cost.Records != 0 {
			publicationTicks++
			peak.Records = max(peak.Records, cost.Records)
			peak.Bytes = max(peak.Bytes, cost.Bytes)
		}
		return changes
	}
	if changes := step(state, nil); len(changes) != 0 || len(projection.resident) != 0 {
		t.Fatal("an entirely cold map materialized mechanism graphs")
	}
	changes := step(nil, nearby)
	if len(changes) == 0 || len(projection.resident) >= hotCount {
		t.Fatal("dense warm-up did not use a bounded publication batch")
	}
	state = &netcode.WorldStateInput{Revision: 2, Data: projectedMechanism(t, *layout, activeKey)}
	for range 10 {
		changes = step(state, nearby)
		state = nil
		roots := make(map[string]int)
		for _, change := range changes {
			id, _, _ := strings.Cut(change.Record.ID, ".")
			roots[id]++
		}
		for id, count := range roots {
			if count != 7 {
				t.Fatalf("root %s was split across ticks (%d records)", id, count)
			}
		}
		if len(changes) == 0 {
			break
		}
	}
	if len(projection.resident) != hotCount || !projection.resident[activeKey].active {
		t.Fatal("warm-up either activated a cold root or lost an edit waiting in the queue")
	}
	for range 10 {
		changes = step(nil, nil)
		if len(changes) == 0 {
			break
		}
		for _, change := range changes {
			if !change.Remove {
				t.Fatal("departed region published a new root")
			}
		}
	}
	if len(projection.resident) != 0 {
		t.Fatal("the queue kept unused graph roots resident")
	}
	t.Logf("warmed and retired %d nearby roots over %d publication ticks (peak %d records, %d charged bytes); %d cold roots stayed unbound",
		hotCount, publicationTicks, peak.Records, peak.Bytes, coldCount)
}

func TestExpeditionPuzzleDoorOpensMovementAndSurvivesReload(t *testing.T) {
	layout := residencyLayout(0)
	layout.Camp.X = 980
	layout.Blockers = nil
	door := residencyRect(1_000, 480, 1_010, 530)
	layout.WorldObjects = []exploration.WorldObject{{Key: "switch", Name: "Switch", Position: exploration.Point{X: 5_000, Z: 500},
		Radius: 100, OpensDoor: &door}}
	lib := expeditionLibrary(t)
	const player netcode.ActorID = 7
	input := netcode.TickInput{Seats: []netcode.SeatChange{{Actor: player, Join: true}},
		Players:    []netcode.PlayerInput{{Actor: player, Observing: true, Move: netcode.Direction{X: 1}}},
		WorldState: &netcode.WorldStateInput{Revision: 1, Data: []byte(`{}`)}}
	e := residencyWorld(t, lib, layout)
	if frame := residencyStep(t, e, input); residencyActor(t, frame, player).X >= 1_000 {
		t.Fatal("closed door did not block the authoritative simulation")
	}
	input.Seats = nil
	input.WorldState = &netcode.WorldStateInput{Revision: 2, Data: projectedMechanism(t, layout, "switch")}
	frame := residencyStep(t, e, input)
	if residencyActor(t, frame, player).X <= 1_010 {
		t.Fatal("activating the mechanism did not open the door for C++ movement")
	}
	if len(frame.RegionChanges) != 1 || frame.RegionChanges[0].Record.Collection != exploration.OpenDoorCollection ||
		string(frame.RegionChanges[0].Record.Data) != "switch" || frame.RegionChanges[0].X != 1_000 {
		t.Fatalf("players near the gate require its record even when far from the switch: %+v", frame.RegionChanges)
	}
	saved, err := e.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	restored := residencyWorld(t, lib, layout)
	if err := restored.RestoreReplayState(saved); err != nil {
		t.Fatal(err)
	}
	if seed := restored.regionSeed(); len(seed) != 1 || seed[0].Record.Collection != exploration.OpenDoorCollection {
		t.Fatalf("restored baseline forgot the open gate: %+v", seed)
	}
	input.WorldState = nil
	input.Players[0].Move.X = -1
	if frame := residencyStep(t, restored, input); residencyActor(t, frame, player).X >= 1_000 {
		t.Fatal("restoring the warm block closed the persisted door")
	}
	fresh := residencyWorld(t, lib, layout)
	input.Seats = []netcode.SeatChange{{Actor: player, Join: true}}
	input.WorldState = &netcode.WorldStateInput{Revision: 2, Data: projectedMechanism(t, layout, "switch")}
	input.Players[0].Move.X = 1
	if frame := residencyStep(t, fresh, input); residencyActor(t, frame, player).X <= 1_010 {
		t.Fatal("reopening the personal world forgot its previously unlocked door")
	}
	input.WorldState = &netcode.WorldStateInput{Revision: 3, Data: []byte(`{}`)}
	reset := residencyWorld(t, lib, layout)
	if frame := residencyStep(t, reset, input); residencyActor(t, frame, player).X >= 1_000 {
		t.Fatal("reopening a reset puzzle allowed walking through the closed door")
	}
	input.WorldState = &netcode.WorldStateInput{Revision: 4, Data: projectedMechanism(t, layout, "switch")}
	input.Seats = nil
	if frame := residencyStep(t, reset, input); residencyActor(t, frame, player).X <= 1_010 {
		t.Fatal("the reopened puzzle could not be solved again")
	}
}
