package netcode

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"testing"
)

func regionalDoor(id string, space uint32, x, z int32, value string) RegionChange {
	return RegionChange{Record: RoomRecord{Collection: "doors", ID: id, Data: []byte(value)}, Space: space, X: x, Z: z}
}

func removeDoor(id string) RegionChange {
	return RegionChange{Record: RoomRecord{Collection: "doors", ID: id}, Remove: true}
}

type regionalTestWorld struct {
	*testWorld
	grid         RecordGrid
	seed         []RegionChange
	changes      map[Tick][]RegionChange
	checkHistory bool
}

func (w *regionalTestWorld) RecordGrid() RecordGrid { return w.grid }

func (w *regionalTestWorld) InitialFrame() (Frame, error) {
	frame, err := w.testWorld.InitialFrame()
	frame.RegionChanges = w.seed
	return frame, err
}

func (w *regionalTestWorld) Step(input TickInput, history History) (Frame, error) {
	if w.checkHistory {
		// This world depends on the rewind buffer across indexed replay seeks.
		want := []string{"a", "b", "", "d"}
		start := Tick(0)
		if input.Tick > 3 {
			start = input.Tick - 3
		}
		for tick := start; tick < input.Tick; tick++ {
			value := want[min(tick, 3)]
			record, sampled, found := history.(RecordHistory).RecordAt(tick, "doors", "n")
			if sampled != tick || found != (value != "") || string(record.Data) != value {
				return Frame{}, fmt.Errorf("regional history at %d: sample %d, found %v, value %q", tick, sampled, found, record.Data)
			}
			placed, sampled, exists := history.(RegionalHistory).RegionAt(tick, "doors", "n")
			x := []int32{-8, 7, 0, -1, -2}[min(tick, 4)]
			space := []uint32{1, 2, 0, 3}[min(tick, 3)]
			if sampled != tick || exists != found || placed.X != x || placed.Space != space {
				return Frame{}, fmt.Errorf("regional placement at %d: sampled %d, found %t, space %d, x %d", tick, sampled, exists, placed.Space, placed.X)
			}
		}
	}
	frame, err := w.testWorld.Step(input, history)
	frame.RegionChanges = w.changes[input.Tick]
	return frame, err
}

func (w *regionalTestWorld) SaveReplayState() ([]byte, error) { return json.Marshal(w.players) }
func (w *regionalTestWorld) RestoreReplayState(state []byte) error {
	return json.Unmarshal(state, &w.players)
}

func TestRegionalViewsUseFloorGridOwnerAndGlobalPolicy(t *testing.T) {
	grid := RecordGrid{CellSize: 10, Radius: 1}
	if cellCoordinate(-1, 10) != -1 || cellCoordinate(-10, 10) != -1 || cellCoordinate(-11, 10) != -2 ||
		cellCoordinate(math.MinInt32, 1) != math.MinInt32 || cellCoordinate(math.MaxInt32, 1) != math.MaxInt32 {
		t.Fatal("incorrect floor division")
	}
	seed := []RegionChange{
		regionalDoor("near", 2, -11, -11, "open"), regionalDoor("edge", 2, 9, 9, "open"),
		regionalDoor("outside", 2, 10, 0, "closed"), regionalDoor("floor", 1, -1, -1, "closed"),
		regionalDoor("mine", 2, -1, -1, "open"), regionalDoor("hidden", 2, -1, -1, "open"),
	}
	seed[4].Record.Owner = 7
	seed[5].Record.Owner = 8
	changes, err := normalizeRegionChanges(seed, 0, &grid)
	if err != nil {
		t.Fatal(err)
	}
	seed[0].Record.Data[0] = '?'
	room := &Room{latest: newHistory(4, Frame{RegionGrid: &grid, RegionChanges: changes})}
	frame := Frame{Actors: []ActorState{{ID: 7, Space: 2, X: -1, Z: -1}},
		Records: []RoomRecord{{Collection: "a", ID: "clock"}, {Collection: "z", ID: "private", Owner: 8}}}
	var visited []string
	room.visibleRecord = func(_ ActorState, record RoomRecord) bool {
		visited = append(visited, record.ID)
		return record.ID != "edge"
	}
	view, ok := room.recordView(7, frame)
	if !ok {
		t.Fatal("view exceeds budget")
	}
	records := view.ordered()
	if len(records) != 3 || records[0].ID != "clock" || records[1].ID != "mine" || records[2].ID != "near" || string(records[2].Data) != "open" {
		t.Fatalf("wrong view: %+v", view)
	}
	slices.Sort(visited)
	if !slices.Equal(visited, []string{"clock", "edge", "mine", "near"}) {
		t.Fatalf("visited private or distant records: %v", visited)
	}
}

func TestRegionalHistoryMutationsAndIndexedReplay(t *testing.T) {
	factory := func([]byte) (World, error) {
		return &regionalTestWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)},
			grid: RecordGrid{CellSize: 8}, seed: []RegionChange{regionalDoor("n", 1, -8, 0, "a")},
			changes:      map[Tick][]RegionChange{1: {regionalDoor("n", 2, 7, 0, "b")}, 2: {removeDoor("n")}, 3: {regionalDoor("n", 3, -1, 0, "d")}, 4: {regionalDoor("n", 3, -2, 0, "d")}},
			checkHistory: true}, nil
	}
	config := DefaultRoomConfig()
	config.RewindTicks = 2
	var journal bytes.Buffer
	room, err := newRoom("regional", RoomOptions{Config: config, NewWorld: factory, Ruleset: "test/v1", Record: &journal})
	if err != nil {
		t.Fatal(err)
	}
	for tick := range 6 {
		space := []uint32{1, 2, 0, 3, 3, 3}[tick]
		for _, probe := range []ActorState{{ID: 1, Space: 1, X: -2}, {ID: 1, Space: 2, X: 1}, {ID: 1, Space: 3, X: -1}} {
			view, fits := room.recordView(1, Frame{Actors: []ActorState{probe}})
			if !fits || (view.count == 1) != (probe.Space == space) {
				t.Fatalf("tick %d, space %d: %+v", tick, probe.Space, view)
			}
		}
		advanceTest(t, room, 1)
	}
	latest, sampled, found := room.HistoricalRecord(0, "doors", "n")
	if !found || sampled != 4 || string(latest.Data) != "d" {
		t.Fatal("incorrect clamp")
	}
	latest.Data[0] = '?'
	if latest, _, _ := room.HistoricalRecord(6, "doors", "n"); string(latest.Data) != "d" {
		t.Fatal("history exposed mutable data")
	}
	room.finish(nil)
	index, err := BuildReplayIndex(bytes.NewReader(journal.Bytes()), int64(journal.Len()), ReplayRulesets{"test/v1": factory}, 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, span := range [][2]Tick{{3, 6}, {1, 5}, {3, 6}, {0, 6}} {
		if err := index.ReadRange(span[0], span[1], nil); err != nil {
			t.Fatal(err)
		}
	}
	otherGrid := func(b []byte) (World, error) {
		world, err := factory(b)
		world.(*regionalTestWorld).grid.CellSize++
		return world, err
	}
	if _, err := (ReplayRulesets{"test/v1": otherGrid}).Verify(bytes.NewReader(journal.Bytes()), nil, false); err == nil {
		t.Fatal("replay accepted a different grid")
	}
}

func TestInvalidRegionalTransitionStopsBeforeJournalAndHistory(t *testing.T) {
	var journal bytes.Buffer
	world := &regionalTestWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)}, grid: RecordGrid{CellSize: 5},
		seed: []RegionChange{regionalDoor("a", 1, 0, 0, "old")}, changes: map[Tick][]RegionChange{
			1: {regionalDoor("a", 2, 4, 4, "invalid"), removeDoor("missing")}}}
	room, err := newRoom("regional-errors", RoomOptions{Config: DefaultRoomConfig(), Ruleset: "test/v1", Record: &journal, NewWorld: func([]byte) (World, error) { return world, nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer room.finish(nil)
	size := journal.Len()
	if err := room.advance(t.Context()); err == nil || journal.Len() != size || room.tick != 0 {
		t.Fatal("invalid regional transition committed")
	}
	if record, _, ok := room.HistoricalRecord(0, "doors", "a"); !ok || string(record.Data) != "old" {
		t.Fatal("partial regional write")
	}
	idx := room.latest.regions
	global := RoomRecord{Collection: "doors", ID: "a"}
	if err := idx.validate(Frame{Records: []RoomRecord{global}}); err == nil {
		t.Fatal("accepted duplicate global and regional key")
	}
	if err := idx.validate(Frame{RegionChanges: []RegionChange{removeDoor("a")}, Records: []RoomRecord{global}}); err != nil {
		t.Fatalf("valid handover to global: %v", err)
	}
	if err := (*regionIndex)(nil).validate(Frame{RegionChanges: world.seed}); err == nil {
		t.Fatal("accepted regional changes without a grid")
	}
	for _, changes := range [][]RegionChange{{world.seed[0], world.seed[0]}, {removeDoor("a")}, make([]RegionChange, MaxRegionalRecords+1)} {
		if _, err := normalizeRegionChanges(changes, 0, nil); err == nil {
			t.Fatal("invalid initial region changes accepted")
		}
	}
	if _, err := normalizeRegionChanges(make([]RegionChange, MaxRegionChangesPerTick+1), 1, nil); err == nil {
		t.Fatal("oversized tick accepted")
	}
	for _, grid := range []RecordGrid{{}, {CellSize: 1, Radius: 9}} {
		if err := grid.Validate(); err == nil {
			t.Fatal("invalid grid")
		}
	}
}

// Position each seat four cells apart. Every visible cell contains 256 fields;
// the writer occupies a separate cell outside all eight neighborhoods.
func regionalLoadRoom(t testing.TB, cells int) (*Room, Frame, RegionChange) {
	t.Helper()
	const fields = 256
	seed := make([]RegionChange, 0, cells*fields)
	for c := range cells {
		for f := range fields {
			seed = append(seed, regionalDoor(fmt.Sprintf("gate-%04d.%03d", c, f), 1, int32(c*40), 0, "0"))
		}
	}
	grid := RecordGrid{CellSize: 10, Radius: 1}
	changes, err := normalizeRegionChanges(seed, 0, &grid)
	if err != nil {
		t.Fatal(err)
	}
	room := &Room{config: DefaultRoomConfig(), seats: make(map[ActorID]*seat), latest: newHistory(18, Frame{RegionGrid: &grid, RegionChanges: changes})}
	var frame Frame
	for n := range 8 {
		id := ActorID(n + 1)
		frame.Actors = append(frame.Actors, ActorState{ID: id, Space: 1, X: int32(n * 40)})
		room.seats[id] = &seat{id: id, peer: newPeer(Connection(id), room.config.ReliableQueueSize)}
	}
	for _, actor := range frame.Actors {
		view, fits := room.recordView(actor.ID, frame)
		if !fits || view.count != fields {
			t.Fatalf("unexpected local field count %d", view.count)
		}
		room.seats[actor.ID].records = view
	}
	return room, frame, changes[len(changes)-1]
}

func TestRegionalViewCacheStaysLocalWithEightSeats(t *testing.T) {
	room, frame, remote := regionalLoadRoom(t, 80)
	remote.Record.Data = []byte("1")
	room.latest.append(1, Frame{RegionChanges: []RegionChange{remote}})
	for _, actor := range frame.Actors {
		view, fits := room.recordView(actor.ID, frame)
		s := room.seats[actor.ID]
		if !fits || view.count != 256 || s.records != view {
			t.Fatal("distant write rebuilt seat", actor.ID)
		}
		room.publishRecords(s, view)
		if s.peer.queuedReliable() != 0 {
			t.Fatal("distant write emitted a patch")
		}
	}
	// Entering, leaving and re-entering an empty neighbor must invalidate the
	// view. The other seven seats retain their immutable slices throughout.
	add := regionalDoor("new", 1, -1, -1, "open")
	for i, change := range []RegionChange{add, removeDoor("new"), add} {
		room.latest.append(Tick(i+2), Frame{RegionChanges: []RegionChange{change}})
		view, _ := room.recordView(1, frame)
		count := 257
		if change.Remove {
			count = 256
		}
		if view.count != count {
			t.Fatalf("tick %d, %d fields", i+2, view.count)
		}
		for id := ActorID(2); id <= 8; id++ {
			other, _ := room.recordView(id, frame)
			if other != room.seats[id].records {
				t.Fatal("nearby update invalidated a distant seat", id)
			}
		}
	}
	view, _ := room.recordView(1, frame)
	frame.Actors[0].X = 9
	same, _ := room.recordView(1, frame)
	if same != view {
		t.Fatal("motion within a cell invalidated visibility")
	}
	frame.Actors[0].X = 40
	moved, _ := room.recordView(1, frame)
	if moved.count != 256 || moved.ordered()[0].ID != "gate-0001.000" {
		t.Fatal("cell crossing retained stale fields")
	}
	frame.Actors[0].Space = 2
	moved, _ = room.recordView(1, frame)
	if moved.count != 0 {
		t.Fatal("floor crossing retained stale fields")
	}
}

func BenchmarkRegionalPublicationEightDistantSeats(b *testing.B) {
	for _, cells := range []int{9, 128} {
		b.Run(fmt.Sprintf("%d-world-fields", cells*256), func(b *testing.B) {
			room, frame, remote := regionalLoadRoom(b, cells)
			payloads := [2][]byte{[]byte("1"), []byte("0")}
			frame.RegionChanges = []RegionChange{remote}
			b.ReportAllocs()
			for b.Loop() {
				frame.RegionChanges[0].Record.Data = payloads[room.tick%2]
				room.tick++
				tickFrame, err := normalizeFrame(frame, TickInput{Tick: room.tick}, room.config)
				if err != nil {
					b.Fatal(err)
				}
				if err := room.latest.regions.validate(tickFrame); err != nil {
					b.Fatal(err)
				}
				room.latest.append(room.tick, tickFrame)
				for _, actor := range frame.Actors {
					view, fits := room.recordView(actor.ID, tickFrame)
					if !fits {
						b.Fatal("view overflow")
					}
					room.publishRecords(room.seats[actor.ID], view)
				}
			}
		})
	}
}

func TestRegionalViewCacheWithGlobalWeather(t *testing.T) {
	room, frame, remote := regionalLoadRoom(t, 9)
	weather := func(value string) []RoomRecord {
		return []RoomRecord{{Collection: "world", ID: "weather", Data: []byte(value)}}
	}
	frame.Records = room.latest.append(1, Frame{Records: weather("clear")})
	old, fits := room.recordView(1, frame)
	if !fits || old.count != 257 {
		t.Fatal("global weather missing")
	}
	remote.Record.Data = []byte("1")
	frame.Records = room.latest.append(2, Frame{Records: weather("clear"), RegionChanges: []RegionChange{remote}})
	next, _ := room.recordView(1, frame)
	if old != next {
		t.Fatal("equal global output and a remote edit rebuilt the near view")
	}
	frame.Records = room.latest.append(3, Frame{Records: weather("rain")})
	next, _ = room.recordView(1, frame)
	if next.count != 257 || old == next || string(next.ordered()[256].Data) != "rain" {
		t.Fatal("changed global output not delivered")
	}
	frame.Records = room.latest.append(4, Frame{})
	next, _ = room.recordView(1, frame)
	if next.count != 256 {
		t.Fatal("removed weather still visible")
	}
}

func TestMapResidentBudgetExceedsOneSeatWorkingSet(t *testing.T) {
	const total = 70_000
	seed := make([]RegionChange, total)
	for i := range seed {
		// One hundred fields per cell. The test player spawns at x=20 in cell zero.
		seed[i] = regionalDoor(fmt.Sprintf("door-%05d", i), 0, int32(i/100*100), 0, "on")
	}
	factory := func(grid RecordGrid) WorldFactory {
		return func([]byte) (World, error) {
			return &regionalTestWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)}, grid: grid, seed: seed}, nil
		}
	}
	grid := RecordGrid{CellSize: 100}
	if _, err := newRoom("default-map", RoomOptions{Config: DefaultRoomConfig(), NewWorld: factory(grid)}); err == nil {
		t.Fatal("default budget accepted 70,000 regional records")
	}
	grid.MaxRecords, grid.MaxBytes = total, 64<<20
	var journal bytes.Buffer
	room, err := newRoom("large-map", RoomOptions{Config: DefaultRoomConfig(), NewWorld: factory(grid), Ruleset: "test/v1", Record: &journal})
	if err != nil {
		t.Fatal(err)
	}
	p, welcome := joinTest(t, room, 1, "local", nil)
	if len(welcome.Records) != 100 || welcome.Records[0].Key.Id != seed[0].Record.ID || welcome.Records[99].Key.Id != seed[99].Record.ID || p.queuedReliable() != 0 {
		t.Fatal("welcome did not contain only the nearby hundred records")
	}
	last := seed[total-1]
	if result, _, found := room.HistoricalRegion(room.tick, last.Record.Collection, last.Record.ID); !found || result.X != last.X {
		t.Fatal("distant record missing from authority")
	}
	room.finish(nil)
	var header journalHeader
	if err := json.NewDecoder(bytes.NewReader(journal.Bytes())).Decode(&header); err != nil || header.RegionGrid == nil || *header.RegionGrid != grid {
		t.Fatalf("journal did not record budget: %+v, %v", header.RegionGrid, err)
	}
	if _, err := (ReplayRulesets{"test/v1": factory(grid)}).Verify(bytes.NewReader(journal.Bytes()), nil, false); err != nil {
		t.Fatal(err)
	}
}

func TestRegionalCountAndByteBudgetOnSeedAndStep(t *testing.T) {
	first := regionalDoor("a", 0, 0, 0, "1")
	second := regionalDoor("b", 0, 0, 0, "1")
	large := regionalDoor("a", 0, 0, 0, "12")
	size := int64(first.Record.budgetSize())
	for _, tc := range []struct {
		name     string
		grid     RecordGrid
		overflow []RegionChange
	}{
		{"count", RecordGrid{CellSize: 10, MaxRecords: 1}, []RegionChange{first, second}},
		{"bytes", RecordGrid{CellSize: 10, MaxBytes: size}, []RegionChange{large}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			world := &regionalTestWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)}, grid: tc.grid, seed: tc.overflow}
			options := RoomOptions{Config: DefaultRoomConfig(), NewWorld: func([]byte) (World, error) { return world, nil }}
			if _, err := newRoom("excess-seed", options); err == nil {
				t.Fatal("accepted oversized seed")
			}
			world.seed = []RegionChange{second}
			world.changes = map[Tick][]RegionChange{1: {removeDoor("b"), first}, 2: tc.overflow}
			room, err := newRoom("at-cap", options)
			if err != nil {
				t.Fatal(err)
			}
			defer room.finish(nil)
			advanceTest(t, room, 1) // One removal and one insertion keep the working set at the budget.
			if err := room.advance(t.Context()); err == nil || room.tick != 1 {
				t.Fatal("accepted an oversized tick")
			}
			result, _, found := room.HistoricalRegion(2, "doors", "a")
			if !found || string(result.Record.Data) != "1" {
				t.Fatal("failed step partially modified the index")
			}
		})
	}
	if (RecordGrid{CellSize: 1, MaxRecords: -1}).Validate() == nil || (RecordGrid{CellSize: 1, MaxBytes: -1}).Validate() == nil {
		t.Fatal("negative resident budget accepted")
	}
}
