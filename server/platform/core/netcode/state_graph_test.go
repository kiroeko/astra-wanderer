package netcode

import (
	"bytes"
	"crypto/sha256"
	"slices"
	"testing"
)

const graphTestDefinition = `{
  "version": 1,
  "collection": "gates.graph",
  "root": "room",
  "types": {
    "room": [{"name":"gates","type":"map","target":"gate"},{"name":"order","type":"list","target":"gate"},
             {"name":"favorite","type":"ref","target":"gate"}],
    "gate": [{"name":"open","type":"bool"},{"name":"angle","type":"float64"},{"name":"hint","type":"string"},
             {"name":"locks","type":"map","target":"lock"}],
    "lock": [{"name":"progress","type":"int64"},{"name":"gate","type":"ref","target":"gate"}]
  }
}`

type graphTestRoom struct {
	ID       string
	Gates    map[string]*graphTestGate
	Order    []*graphTestGate
	Favorite *graphTestGate
}

type graphTestGate struct {
	Guid  string `json:"id"`
	Open  bool
	Angle float64
	Hint  *string
	Locks map[string]*graphTestLock
}

type graphTestLock struct {
	ID       string
	Progress int64
	Gate     *graphTestGate
}

func bindGraphFixture(t *testing.T) (*BoundStateGraph, *graphTestRoom, *graphTestGate) {
	t.Helper()
	decl, err := ParseStateGraph([]byte(graphTestDefinition))
	if err != nil {
		t.Fatal(err)
	}
	if decl.Fingerprint() != sha256.Sum256([]byte(graphTestDefinition)) {
		t.Fatal("graph fingerprint did not hash the exact declaration")
	}
	gate := &graphTestGate{Guid: "north", Angle: 9}
	gate.Locks = map[string]*graphTestLock{"main": {ID: "bolt", Progress: 4, Gate: gate}}
	room := &graphTestRoom{ID: "room", Gates: map[string]*graphTestGate{"north": gate}, Order: []*graphTestGate{gate}, Favorite: gate}
	bound, err := decl.Bind(7, room)
	if err != nil {
		t.Fatal(err)
	}
	return bound, room, gate
}

func TestStateGraphTracksNestedFieldsAndSharedReferences(t *testing.T) {
	bound, _, gate := bindGraphFixture(t)
	first, err := bound.AppendRecords(nil)
	if err != nil {
		t.Fatal(err)
	}
	wantIDs := []string{"room.bolt", "room.bolt.gate", "room.bolt.progress", "room.north", "room.north.angle",
		"room.north.locks.main", "room.north.open", "room.room", "room.room.favorite", "room.room.gates.north", "room.room.order.0"}
	ids := make([]string, 0, len(first))
	for _, record := range first {
		ids = append(ids, record.ID)
		if record.Collection != "gates.graph" || record.Owner != 7 {
			t.Fatalf("record misplaced: %+v", record)
		}
	}
	if !slices.Equal(ids, wantIDs) {
		t.Fatalf("deterministic shared and cyclic graph IDs = %v, want %v", ids, wantIDs)
	}
	for _, index := range []int{1, 8, 9, 10} {
		if string(first[index].Data) != `"north"` {
			t.Fatalf("reference did not point to the shared node: %+v", first[index])
		}
	}
	gate.Locks["main"].Progress = 5
	edited, err := bound.AppendRecords(nil)
	if err != nil {
		t.Fatal(err)
	}
	transfer := recordTransfer{previous: first, current: edited}
	if !transfer.advance() {
		t.Fatal("one field edit did not produce a patch")
	}
	patch := transfer.nextPart(1)
	if patch.MoreParts || len(patch.Upserts) != 1 || len(patch.Removed) != 0 ||
		patch.Upserts[0].Key.Id != "room.bolt.progress" || string(patch.Upserts[0].Data) != "5" {
		t.Fatalf("patch for one field edit = %v", patch)
	}
	if &first[4].Data[0] != &edited[4].Data[0] {
		t.Fatal("unchanged field was serialized again")
	}
}

func TestStateGraphRegionChangesAreAtomicAndTrackCollectionLifecycle(t *testing.T) {
	bound, room, gate := bindGraphFixture(t)
	publish := func(space uint32, x int32) []RegionChange {
		t.Helper()
		changes, err := bound.AppendRegionChanges(nil, space, x, 9)
		if err != nil {
			t.Fatal(err)
		}
		return changes
	}
	requireEdit := func(changes []RegionChange, id, value string) {
		t.Helper()
		if len(changes) != 1 || changes[0].Remove || changes[0].Record.ID != id || string(changes[0].Record.Data) != value {
			t.Fatalf("wanted %s = %s, got %+v", id, value, changes)
		}
	}
	if first, steady := publish(2, -1), publish(2, -1); len(first) != 11 || len(steady) != 0 {
		t.Fatalf("first capture sent %d and unchanged capture sent %d records", len(first), len(steady))
	}
	gate.Open = true
	room.Gates["bad.key"] = gate
	sentinel := []RegionChange{{Space: 99}}
	if changes, err := bound.AppendRegionChanges(sentinel, 2, -1, 9); err == nil || len(changes) != 1 || changes[0].Space != 99 {
		t.Fatalf("an invalid graph emitted a partial capture: %+v, %v", changes, err)
	}
	delete(room.Gates, "bad.key")
	requireEdit(publish(2, -1), "room.north.open", "true")
	hint := "safe"
	gate.Hint = &hint
	requireEdit(publish(2, -1), "room.north.hint", `"safe"`)
	room.Order = append(room.Order, gate)
	requireEdit(publish(2, -1), "room.room.order.1", `"north"`)

	gate.Hint = nil
	delete(gate.Locks, "main")
	room.Order = room.Order[:1]
	removed := publish(2, -1)
	wantIDs := []string{"room.bolt", "room.bolt.gate", "room.bolt.progress", "room.north.hint", "room.north.locks.main", "room.room.order.1"}
	for i, edit := range removed {
		if i >= len(wantIDs) || !edit.Remove || edit.Record.ID != wantIDs[i] {
			t.Fatalf("wrong removed keys: %+v", removed)
		}
	}
	if len(removed) != len(wantIDs) {
		t.Fatalf("incomplete collection removal: %+v", removed)
	}
	moved := publish(3, -14)
	if len(moved) != 7 || moved[0].Space != 3 || moved[0].X != -14 || moved[0].Record.Owner != 7 {
		t.Fatalf("move did not relocate the full visible graph: %+v", moved)
	}
	if removed, empty := bound.RemoveRegionRecords(nil), bound.RemoveRegionRecords(nil); len(removed) != 7 || len(empty) != 0 {
		t.Fatalf("unpublishing graph returned %+v then %+v", removed, empty)
	}
	if rebuilt := publish(3, -14); len(rebuilt) != 7 {
		t.Fatalf("residency reentry did not emit a full view: %+v", rebuilt)
	}
}

func TestStateGraphRejectsDuplicateIDsAndNilCollectionElements(t *testing.T) {
	bound, room, gate := bindGraphFixture(t)
	other := *gate
	room.Favorite = &other
	if records, err := bound.AppendRecords(nil); err == nil || len(records) != 0 {
		t.Fatalf("graph accepted distinct objects with a shared ID: %+v, %v", records, err)
	}
	room.Favorite = nil
	room.Order = append(room.Order, nil)
	if records, err := bound.AppendRecords(nil); err == nil || len(records) != 0 {
		t.Fatalf("graph accepted a nil list item: %+v, %v", records, err)
	}
	room.Order = room.Order[:1]
	if records, err := bound.AppendRecords(nil); err != nil || len(records) != 10 {
		t.Fatalf("graph did not recover after a rejected publication: %+v, %v", records, err)
	}
}

func TestStateGraphRegionalCapacityLeavesPublishedBaselineIntact(t *testing.T) {
	decl, err := ParseStateGraph([]byte(`{"version":1,"collection":"nodes.graph","root":"node",
		"types":{"node":[{"name":"nodes","type":"list","target":"node"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	type node struct {
		ID    string
		Nodes []*node
	}
	root := &node{ID: "root"}
	root.Nodes = make([]*node, MaxRegionChangesPerTick-1)
	for i := range root.Nodes {
		root.Nodes[i] = root
	}
	bound, err := decl.Bind(0, root)
	if err != nil {
		t.Fatal(err)
	}
	first, err := bound.AppendRegionChanges(nil, 0, 0, 0)
	if err != nil || len(first) != MaxRegionChangesPerTick {
		t.Fatalf("capture at capacity emitted %d entries: %v", len(first), err)
	}
	if failed, err := bound.AppendRegionChanges(first[:1], 1, 0, 0); err == nil || len(failed) != 1 {
		t.Fatalf("combined regional changes above the tick budget emitted %d entries: %v", len(failed), err)
	}
	root.Nodes = append(root.Nodes, root)
	if failed, err := bound.AppendRegionChanges(nil, 0, 0, 0); err == nil || len(failed) != 0 {
		t.Fatalf("graph above capacity emitted %d entries: %v", len(failed), err)
	}
	root.Nodes = root.Nodes[:len(root.Nodes)-2]
	edits, err := bound.AppendRegionChanges(nil, 0, 0, 0)
	if err != nil || len(edits) != 1 || !edits[0].Remove || edits[0].Record.ID != "root.root.nodes.4094" {
		t.Fatalf("publication failures changed the room baseline: %+v, %v", edits, err)
	}
}

type graphRoomWorld struct {
	*recordEventWorld
	graph *BoundStateGraph
}

func (w *graphRoomWorld) Step(input TickInput, history History) (Frame, error) {
	frame, err := w.recordEventWorld.Step(input, history)
	if err != nil {
		return Frame{}, err
	}
	frame.RegionChanges, err = w.graph.AppendRegionChanges(nil, 0, 1, 0)
	return frame, err
}

func TestStateGraphRoomPatchesRespectCompleteRootVisibility(t *testing.T) {
	bound, _, gate := bindGraphFixture(t)
	bound.owner = 0
	world := &graphRoomWorld{graph: bound, recordEventWorld: &recordEventWorld{
		testWorld: &testWorld{players: make(map[ActorID]ActorState)}, positions: map[ActorID]int32{1: 1, 2: 1},
	}}
	room, err := newRoom("state-graph", RoomOptions{
		Config:      DefaultRoomConfig(),
		StateGraphs: []*StateGraph{bound.schema},
		NewWorld:    func([]byte) (World, error) { return world, nil },
		VisibleRecord: func(actor ActorState, record RoomRecord) bool {
			if record.Collection != "gates.graph" || record.ID != "room" || len(record.Data) != 0 {
				t.Fatalf("visibility callback observed an individual graph record: %+v", record)
			}
			return actor.ID == 1
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.finish(nil) })
	first, welcome := joinTest(t, room, 1, "visible", nil)
	digest := bound.schema.Fingerprint()
	contracts := welcome.StateContracts.Collections
	if len(welcome.Records) != 11 || len(contracts) != 1 || contracts[0].Collection != "gates.graph" ||
		!bytes.Equal(contracts[0].GraphFingerprint, digest[:]) {
		t.Fatalf("unexpected graph welcome: %v", welcome)
	}
	second, hidden := joinTest(t, room, 2, "hidden", nil)
	if len(hidden.Records) != 0 {
		t.Fatalf("a nearby denied observer saw part of the graph: %v", hidden.Records)
	}
	gate.Locks["main"].Progress = 99
	advanceTest(t, room, 1)
	edit := recvTest(t, first).GetRecords()
	if edit.GetMoreParts() || len(edit.GetUpserts()) != 1 || len(edit.GetRemoved()) != 0 ||
		edit.Upserts[0].Key.Id != "room.bolt.progress" || string(edit.Upserts[0].Data) != "99" {
		t.Fatalf("expected only the edited nested field: %v", edit)
	}
	advanceTest(t, room, 1)
	if first.queuedReliable()+second.queuedReliable() != 0 {
		t.Fatal("the unchanged graph or a hidden field sent a reliable message")
	}
	delete(gate.Locks, "main")
	advanceTest(t, room, 1)
	deleted := recvTest(t, first).GetRecords()
	if deleted.GetMoreParts() || len(deleted.GetUpserts()) != 0 || len(deleted.GetRemoved()) != 4 ||
		deleted.Removed[0].Id != "room.bolt" || deleted.Removed[3].Id != "room.north.locks.main" {
		t.Fatalf("expected the eliminated edge and unreachable node in one patch: %v", deleted)
	}
	world.positions[1] = 21
	advanceTest(t, room, 1)
	departure := recvTest(t, first).GetRecords()
	if departure.GetMoreParts() || len(departure.GetUpserts()) != 0 || len(departure.GetRemoved()) != 7 {
		t.Fatalf("leaving AOI did not retire the complete root: %v", departure)
	}
	world.positions[1] = 1
	advanceTest(t, room, 1)
	reentry := recvTest(t, first).GetRecords()
	if reentry.GetMoreParts() || len(reentry.GetUpserts()) != 7 || len(reentry.GetRemoved()) != 0 ||
		second.queuedReliable() != 0 {
		t.Fatalf("returning to AOI did not reestablish the scoped graph: %v", reentry)
	}
}
