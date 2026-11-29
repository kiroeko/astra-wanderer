package netcode

import (
	"bytes"
	"fmt"
	"slices"
	"testing"
)

// Two adjacent nine-cell neighborhoods have six cells in common. Only three
// small fields enter and three leave per crossing, irrespective of shared size.
func boundaryRoom(t testing.TB, commonFields int) (*Room, Frame) {
	t.Helper()
	grid := RecordGrid{CellSize: 100, Radius: 1}
	var seed []RegionChange
	for x := 0; x < 4; x++ {
		for z := 0; z < 3; z++ {
			count := 1
			if x == 1 || x == 2 {
				count = commonFields
			}
			for f := range count {
				seed = append(seed, regionalDoor(fmt.Sprintf("c%d%d.%04d", x, z, f), 0, int32((x-1)*100), int32((z-1)*100), "1"))
			}
		}
	}
	changes, err := normalizeRegionChanges(seed, 0, &grid)
	if err != nil {
		t.Fatal(err)
	}
	room := &Room{config: DefaultRoomConfig(), latest: newHistory(4, Frame{RegionGrid: &grid, RegionChanges: changes}), seats: make(map[ActorID]*seat)}
	var frame Frame
	for n := range 8 {
		id := ActorID(n + 1)
		frame.Actors = append(frame.Actors, ActorState{ID: id, X: 99})
		room.seats[id] = &seat{id: id, peer: newPeer(Connection(id), 128)}
	}
	for _, actor := range frame.Actors {
		selection, fits := room.recordView(actor.ID, frame)
		if !fits {
			t.Fatal("view too large")
		}
		room.seats[actor.ID].records = selection
	}
	return room, frame
}

func BenchmarkEightSeatsCrossNineCellBoundary(b *testing.B) {
	for _, fields := range []int{16, 1024} {
		b.Run(fmt.Sprintf("%d-shared-fields", fields*6), func(b *testing.B) {
			room, frame := boundaryRoom(b, fields)
			b.ReportAllocs()
			for b.Loop() {
				room.tick++
				for i := range frame.Actors {
					frame.Actors[i].X = 99 + int32(room.tick%2)
					s := room.seats[frame.Actors[i].ID]
					view, ok := room.recordView(s.id, frame)
					if !ok {
						b.Fatal("overflow")
					}
					room.publishRecords(s, view)
					select {
					case <-s.peer.pages:
					default:
						b.Fatal("no edge patch")
					}
				}
			}
		})
	}
}

func TestNineCellCrossingsDiffOnlyTheEdgesAndChangedFields(t *testing.T) {
	room, frame := boundaryRoom(t, 1024)
	left := room.seats[1].records
	frame.Actors[0].X = 100
	right, ok := room.recordView(1, frame)
	if !ok || left.count != 6147 || right.count != 6147 {
		t.Fatal("wrong nine-cell view size")
	}
	var diff selectionDelta
	old, next := diff.candidates(left, right)
	if len(old) != 3 || len(next) != 3 {
		t.Fatalf("scanned shared fields: %d old and %d new candidates", len(old), len(next))
	}
	for i := range 3 {
		if old[i].ID != fmt.Sprintf("c0%d.0000", i) || next[i].ID != fmt.Sprintf("c3%d.0000", i) {
			t.Fatal("wrong boundary keys")
		}
	}
	// Public views can be reused by another seat. Returning across the same
	// edge must not rebuild either view, even after a distant cell changes.
	frame.Actors[1].X = 100
	same, _ := room.recordView(2, frame)
	if same != right {
		t.Fatal("crowded public cell duplicated its field selection per seat")
	}
	room.latest.append(1, Frame{RegionChanges: []RegionChange{regionalDoor("far", 1, 100, 0, "1")}})
	for i := range 6 {
		frame.Actors[0].X = 99 + int32(i%2)
		view, _ := room.recordView(1, frame)
		if i%2 == 0 && view != left || i%2 != 0 && view != right {
			t.Fatal("boundary jitter rebuilt an unchanged view")
		}
	}
	// Change one field in all nine currently visible cells. A dense changed
	// cell yields its one changed field; its 1,023 stable fields stay shared.
	var edits []RegionChange
	for x := 1; x <= 3; x++ {
		for z := range 3 {
			edits = append(edits, regionalDoor(fmt.Sprintf("c%d%d.0000", x, z), 0, int32(x-1)*100, int32(z-1)*100, "2"))
		}
	}
	room.latest.append(2, Frame{RegionChanges: edits})
	hot, _ := room.recordView(1, frame)
	old, next = diff.candidates(right, hot)
	if len(old) != 9 || len(next) != 9 {
		t.Fatalf("nine cell single-field edits produced %d/%d candidates", len(old), len(next))
	}
	for i, record := range next {
		if record.ID != edits[i].Record.ID || string(record.Data) != "2" {
			t.Fatal("neighbor edit was stale")
		}
	}
	room.seats[1].records = right
	room.tick = 2
	room.publishRecords(room.seats[1], hot)
	patch := recvTest(t, room.seats[1].peer).GetRecords()
	if patch.GetTick() != 2 || len(patch.Upserts) != 9 || len(patch.Removed) != 0 {
		t.Fatal("neighbor changes did not publish on change tick")
	}
	// The first view is stale after two revisions. Its fallback must reproduce
	// current values even when the producer stopped changing one of the keys.
	edits = []RegionChange{regionalDoor("c10.0001", 0, 0, -100, "3")}
	room.latest.append(3, Frame{RegionChanges: edits})
	latest, _ := room.recordView(1, frame)
	room.seats[1].records = right
	room.tick = 3
	room.publishRecords(room.seats[1], latest)
	patch = recvTest(t, room.seats[1].peer).GetRecords()
	if len(patch.Upserts) != 10 || len(patch.Removed) != 0 || string(patch.Upserts[1].Data) != "3" {
		t.Fatal("catch-up missed an older cell edit")
	}
}

func TestNineCellViewsKeepOwnerAndCustomVisibility(t *testing.T) {
	room, frame := boundaryRoom(t, 1)
	private := regionalDoor("private", 0, 0, 0, "secret")
	private.Record.Owner = 1
	room.latest.append(1, Frame{RegionChanges: []RegionChange{private}})
	for i := range 2 {
		view, _ := room.recordView(frame.Actors[i].ID, frame)
		if got := slices.ContainsFunc(view.ordered(), func(r RoomRecord) bool { return r.ID == "private" }); got != (i == 0) {
			t.Fatalf("private key visibility for seat %d: %t", i+1, got)
		}
	}
	room.visibleRecord = func(_ ActorState, r RoomRecord) bool { return r.ID == "private" }
	mine, _ := room.recordView(1, frame)
	if mine.count != 1 {
		t.Fatal("custom filter was skipped")
	}
	room.visibleRecord = func(ActorState, RoomRecord) bool { return false }
	hidden, _ := room.recordView(1, frame)
	if hidden.count != 0 {
		t.Fatal("custom filter was cached across ticks")
	}
}

func TestVisibleKeyMigrationAcrossCellsGlobalAndOwner(t *testing.T) {
	room, frame := boundaryRoom(t, 1)
	key := regionalDoor("migrate", 0, 0, 0, "one")
	update := func(tick Tick, changes []RegionChange, global []RoomRecord) {
		room.tick = tick
		frame.Records = room.latest.append(tick, Frame{RegionChanges: changes, Records: global})
		for _, id := range []ActorID{1, 2} {
			view, ok := room.recordView(id, frame)
			if !ok {
				t.Fatal("view overflow")
			}
			room.publishRecords(room.seats[id], view)
		}
	}
	check := func(id ActorID, want string, remove bool) {
		t.Helper()
		p := room.seats[id].peer
		if want == "" && !remove {
			if p.queuedReliable() != 0 {
				t.Fatal("unchanged intersecting key was retransmitted", id)
			}
			return
		}
		patch := recvTest(t, p).GetRecords()
		if remove {
			if len(patch.Removed) != 1 || patch.Removed[0].Id != "migrate" || len(patch.Upserts) != 0 {
				t.Fatal("missing removal", patch)
			}
		} else if len(patch.Upserts) != 1 || patch.Upserts[0].Key.Id != "migrate" || string(patch.Upserts[0].Data) != want || len(patch.Removed) != 0 {
			t.Fatal("invalid key migration upsert", patch)
		}
	}
	update(1, []RegionChange{key}, nil)
	check(1, "one", false)
	check(2, "one", false)
	key.X = 100
	update(2, []RegionChange{key}, nil)
	check(1, "", false)
	check(2, "", false)
	global := key.Record
	global.Data = []byte("global")
	update(3, []RegionChange{removeDoor("migrate")}, []RoomRecord{global})
	check(1, "global", false)
	check(2, "global", false)
	key.Record.Owner = 2
	key.Record.Data = []byte("private")
	update(4, []RegionChange{key}, nil)
	check(1, "", true)
	check(2, "private", false)
	key.Space = 7
	update(5, []RegionChange{key}, nil)
	check(1, "", false)
	check(2, "", true)
}

func TestRegionalPlacementMovesWithoutRepublishingVisibleRecord(t *testing.T) {
	grid := RecordGrid{CellSize: 100, Radius: 1}
	room := &Room{config: DefaultRoomConfig(), latest: newHistory(4, Frame{RegionGrid: &grid}), seats: make(map[ActorID]*seat)}
	frame := Frame{Actors: []ActorState{{ID: 1, X: 30}, {ID: 2, X: 220}}}
	for _, actor := range frame.Actors {
		room.seats[actor.ID] = &seat{id: actor.ID, peer: newPeer(Connection(actor.ID), 128)}
	}
	launch := RegionChange{Record: RoomRecord{Collection: "projectiles", ID: "one", Data: []byte("immutable trajectory")}, X: 30}
	move := func(tick Tick, change RegionChange) {
		t.Helper()
		room.tick = tick
		room.latest.append(tick, Frame{RegionChanges: []RegionChange{change}})
		for _, actor := range frame.Actors {
			view, ok := room.recordView(actor.ID, frame)
			if !ok {
				t.Fatal("view overflow")
			}
			room.publishRecords(room.seats[actor.ID], view)
		}
	}
	assertUpsert := func(id ActorID) {
		t.Helper()
		patch := recvTest(t, room.seats[id].peer).GetRecords()
		if len(patch.GetUpserts()) != 1 || len(patch.GetRemoved()) != 0 ||
			patch.Upserts[0].GetKey().GetId() != launch.Record.ID || !bytes.Equal(patch.Upserts[0].GetData(), launch.Record.Data) {
			t.Fatalf("seat %d did not receive the original trajectory: %v", id, patch)
		}
	}
	assertNoUpdate := func(id ActorID) {
		t.Helper()
		if room.seats[id].peer.queuedReliable() != 0 {
			t.Fatalf("seat %d was sent a trajectory it already had or could not see", id)
		}
	}
	move(1, launch)
	assertUpsert(1)
	assertNoUpdate(2)
	placement := launch
	placement.X = 110
	move(2, placement)
	assertNoUpdate(1)
	assertUpsert(2)
	placement.X = 210
	move(3, placement)
	patch := recvTest(t, room.seats[1].peer).GetRecords()
	if len(patch.GetRemoved()) != 1 || patch.Removed[0].GetId() != launch.Record.ID || len(patch.GetUpserts()) != 0 {
		t.Fatalf("flight should leave the old observer's view: %v", patch)
	}
	assertNoUpdate(2)
	room.seats[2].resetRecords()
	view, ok := room.recordView(2, frame)
	if !ok {
		t.Fatal("reconnecting observer's view overflowed")
	}
	baseline, fits := inlineRecordBaseline(view)
	if !fits || len(baseline) != 1 || !bytes.Equal(baseline[0].GetData(), launch.Record.Data) {
		t.Fatalf("AOI placement did not restore the flight's original trajectory on reconnect: %v", baseline)
	}
}

// Include authoritative edits and history plus actual encoding to all eight
// seats. Every tick one field in each of the nine subscribed cells changes.
func BenchmarkEightSeatsNineActiveCells(b *testing.B) {
	for _, fields := range []int{16, 1024} {
		b.Run(fmt.Sprintf("%d-shared-fields", fields*6), func(b *testing.B) {
			room, frame := boundaryRoom(b, fields)
			for x := 0; x < 3; x++ {
				for z := range 3 {
					frame.RegionChanges = append(frame.RegionChanges, regionalDoor(fmt.Sprintf("c%d%d.0000", x, z), 0, int32(x-1)*100, int32(z-1)*100, "1"))
				}
			}
			values := [2][]byte{[]byte("1"), []byte("2")}
			b.ReportAllocs()
			for b.Loop() {
				room.tick++
				for i := range frame.RegionChanges {
					frame.RegionChanges[i].Record.Data = values[room.tick%2]
				}
				checked, err := normalizeFrame(frame, TickInput{Tick: room.tick}, room.config)
				if err != nil {
					b.Fatal(err)
				}
				if err := room.latest.regions.validate(checked); err != nil {
					b.Fatal(err)
				}
				room.latest.append(room.tick, checked)
				for _, a := range frame.Actors {
					view, ok := room.recordView(a.ID, checked)
					if !ok {
						b.Fatal("overflow")
					}
					s := room.seats[a.ID]
					room.publishRecords(s, view)
					select {
					case <-s.peer.pages:
					default:
						b.Fatal("missing hot cells patch")
					}
				}
			}
		})
	}
}
