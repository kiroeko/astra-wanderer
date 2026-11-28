package netcode

import (
	"bytes"
	"fmt"
	"math"
	"slices"
	"testing"
)

type chunkReplayWorld struct {
	*testWorld
	awake map[ChunkID]bool
}

func (*chunkReplayWorld) RecordGrid() RecordGrid {
	return RecordGrid{CellSize: 10, Radius: 1, SpatialActors: true, IdleGraceTicks: 2}
}

func (*chunkReplayWorld) ChunkExists(c ChunkID) bool {
	return c.Space == 0 && c.X >= 1 && c.X <= 4 && c.Z == 0
}

func (w *chunkReplayWorld) Step(input TickInput, history History) (Frame, error) {
	for _, change := range input.ChunkChanges {
		if !w.ChunkExists(change.Cell) || w.awake[change.Cell] == change.Awake {
			return Frame{}, fmt.Errorf("invalid chunk transition %+v", change)
		}
		if change.Awake {
			w.awake[change.Cell] = true
		} else {
			delete(w.awake, change.Cell)
		}
	}
	frame, err := w.testWorld.Step(input, history)
	frame.Actors[0].Data = []byte{byte(len(w.awake))}
	return frame, err
}

func TestChunkResidencySeamGraceDisconnectAndReplay(t *testing.T) {
	var recording bytes.Buffer
	factory := func([]byte) (World, error) {
		return &chunkReplayWorld{&testWorld{players: make(map[ActorID]ActorState)}, make(map[ChunkID]bool)}, nil
	}
	r, err := newRoom("chunk", RoomOptions{Config: DefaultRoomConfig(), NewWorld: factory, Ruleset: "test/v1", Record: &recording})
	if err != nil {
		t.Fatal(err)
	}
	check := func(awake bool, xs ...int64) {
		t.Helper()
		var want []ChunkChange
		for _, x := range xs {
			want = append(want, ChunkChange{ChunkID{X: x}, awake})
		}
		if !slices.Equal(r.nextChunks, want) {
			t.Fatalf("tick %d: got %v, want %v", r.tick, r.nextChunks, want)
		}
	}
	p, welcome := joinTest(t, r, 1, "one", nil)
	check(true, 1, 2, 3)
	s := r.seats[ActorID(welcome.ActorId)]
	s.move = Direction{X: 1}
	advanceTest(t, r, 1)
	check(true, 4)
	s.move = Direction{X: -1}
	advanceTest(t, r, 1)
	check(true)
	p.gone.Store(true)
	advanceTest(t, r, 1)
	check(false)
	advanceTest(t, r, 1)
	check(false, 4)
	advanceTest(t, r, 1)
	check(false, 1, 2, 3)
	advanceTest(t, r, 1)
	if len(r.chunkActivity.resident) != 0 || len(r.chunkActivity.expiring) != 0 || len(r.chunkActivity.deadline) != 0 {
		t.Fatal("unoccupied chunks or timers retained")
	}
	r.finish(nil)
	if tick, err := Replay(bytes.NewReader(recording.Bytes()), factory, nil); err != nil || tick != 7 {
		t.Fatalf("live/replay chunk scheduling diverged at %d: %v", tick, err)
	}
}

func TestGridStorageBoundsMatchSnapshotAtSignedEdges(t *testing.T) {
	for _, g := range []RecordGrid{{CellSize: 1}, {CellSize: 8000, Radius: 1}, {CellSize: math.MaxInt32, Radius: 8}} {
		for _, coord := range []int32{math.MinInt32, -8001, -8000, -1, 0, 7999, 8000, math.MaxInt32} {
			observer := ActorState{X: coord, Z: ^coord, Space: 1}
			x0, z0, x1, z1 := g.ViewBounds(observer)
			if !(x0 <= observer.X && observer.X <= x1 && z0 <= observer.Z && observer.Z <= z1 &&
				g.InView(observer, 1, x0, z0) && g.InView(observer, 1, x1, z1)) {
				t.Fatalf("wrong bounds: %+v %d", g, coord)
			}
			if x0 > math.MinInt32 && g.InView(observer, 1, x0-1, z0) || z1 < math.MaxInt32 && g.InView(observer, 1, x1, z1+1) ||
				g.InView(observer, 0, x0, z0) {
				t.Fatalf("crossed AOI boundary: %+v %d", g, coord)
			}
		}
	}
}

func TestChunkObserversExchangeAndReturnOnDeadline(t *testing.T) {
	catalog := &chunkReplayWorld{}
	grid := catalog.RecordGrid()
	r := &Room{latest: &historyBuffer{regions: newRegionIndex(&grid)}, seats: map[ActorID]*seat{
		1: {welcomed: true, peer: newPeer(1, 8)}, 2: {welcomed: true, peer: newPeer(2, 8)},
	}}
	step := func(oneID, twoID int32) []ChunkChange {
		r.tick++
		return r.chunkActivity.update(r, catalog, []ActorID{1, 2}, []ActorState{{ID: 1, X: oneID * 10}, {ID: 2, X: twoID * 10}})
	}
	if changes := step(2, 3); len(changes) != 4 {
		t.Fatal(changes)
	}
	if changes := step(3, 2); len(changes) != 0 || len(r.chunkActivity.deadline) != 0 {
		t.Fatal("exchanging centers interrupted the shared residency", changes)
	}
	// Only the first seat watched cell 4. Return on the exact expiry tick.
	for range 2 {
		if changes := step(2, 2); len(changes) != 0 {
			t.Fatal("expired early", changes)
		}
	}
	if changes := step(3, 2); len(changes) != 0 || len(r.chunkActivity.deadline) != 0 {
		t.Fatal("return on deadline must keep cell 4 awake", changes)
	}
}
