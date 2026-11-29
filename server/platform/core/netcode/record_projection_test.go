package netcode

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

const projectionTestSchema = `{"version":1,"collection":"fixtures","fields":[{"name":"angle","type":"float64","unreliable":true},{"name":"live","type":"bool"},{"name":"label","type":"string","unreliable":true}]}`

type projectionTestWorld struct {
	*recordEventWorld
	changes []RegionChange
}

func (w *projectionTestWorld) Step(input TickInput, history History) (Frame, error) {
	frame, err := w.recordEventWorld.Step(input, history)
	frame.RegionChanges = w.changes
	return frame, err
}

func newProjectionTestRoom(t *testing.T, recordInterval, projectionInterval uint32, visible func(ActorState, RoomRecord) bool) (*Room, *projectionTestWorld) {
	return newProjectionPolicyTestRoom(t, recordInterval, projectionInterval, visible, nil)
}

func newProjectionPolicyTestRoom(t *testing.T, recordInterval, projectionInterval uint32, visible func(ActorState, RoomRecord) bool,
	priority func(ActorState, RoomRecord) RecordProjectionPriority,
) (*Room, *projectionTestWorld) {
	t.Helper()
	schema, err := ParseStateSchema([]byte(projectionTestSchema))
	if err != nil {
		t.Fatal(err)
	}
	config := DefaultRoomConfig()
	config.RecordIntervalTicks, config.RecordProjectionIntervalTicks = recordInterval, projectionInterval
	world := &projectionTestWorld{recordEventWorld: &recordEventWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)},
		positions: map[ActorID]int32{1: 1, 2: 21}}}
	room, err := newRoom("record-projection", RoomOptions{Config: config, StateSchemas: []*StateSchema{schema}, VisibleRecord: visible,
		ProjectionPriority: priority,
		NewWorld:           func([]byte) (World, error) { return world, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.finish(nil) })
	return room, world
}

func projectionRecord(field, value string) RoomRecord {
	return RoomRecord{Collection: "fixtures", ID: "north.gate." + field, Data: []byte(value)}
}

func takeRecordProjection(t *testing.T, p *peer) *wire.RecordProjection {
	t.Helper()
	slot := p.recordProjection.Swap(nil)
	if slot == nil {
		return nil
	}
	if len(slot.data) > maxRecordProjectionBytes {
		t.Fatalf("projection has %d bytes, exceeds the GNS cap", len(slot.data))
	}
	var packet wire.Packet
	if err := proto.Unmarshal(slot.data, &packet); err != nil {
		t.Fatal(err)
	}
	projection := packet.GetRecordProjection()
	if len(projection.GetItems()) == 0 || len(projection.Items) > maxRecordProjectionItems {
		t.Fatalf("projection has invalid item count: %v", projection)
	}
	return projection
}

func requireRecordProjection(t *testing.T, p *peer, tick, anchor uint64, value string) {
	t.Helper()
	projection := takeRecordProjection(t, p)
	if projection.GetTick() != tick || len(projection.GetItems()) != 1 || projection.Items[0].AnchorTick != anchor ||
		projection.Items[0].Key.Id != "north.gate.angle" || string(projection.Items[0].Data) != value {
		t.Fatalf("expected angle %q at tick %d, anchor %d, got %v", value, tick, anchor, projection)
	}
}

func TestRecordProjectionIndependentCadenceAndRefresh(t *testing.T) {
	room, world := newProjectionTestRoom(t, 2, 3, nil)
	world.records = []RoomRecord{projectionRecord("angle", "12"), projectionRecord("live", "false")}
	p, welcome := joinTest(t, room, 1, "observer", nil)
	fields := welcome.StateContracts.Collections[0].UnreliableFields
	if len(welcome.Records) != 2 || len(fields) != 2 || fields[0] != "angle" || fields[1] != "label" {
		t.Fatalf("wrong inline values or schema delivery contract: %v", welcome)
	}
	world.records[0].Data, world.records[1].Data = []byte("22"), []byte("true")
	advanceTest(t, room, 1)
	patch := recvTest(t, p).GetRecords()
	if patch.GetTick() != 2 || len(patch.GetUpserts()) != 1 || patch.Upserts[0].Key.Id != "north.gate.live" || p.recordProjection.Load() != nil {
		t.Fatalf("unexpected reliable patch or early projection: %v", patch)
	}
	advanceTest(t, room, 1)
	requireRecordProjection(t, p, 3, 1, "22") // Simulate dropping the first datagram.
	world.events = []WorldEvent{{Kind: 1, AfterRecords: true}}
	advanceTest(t, room, 1)
	checkRecordEventBatch(t, recvTest(t, p).GetEvents(), 4, 2, true, []uint32{1}, []uint32{0})
	world.events = nil
	advanceTest(t, room, 2)
	requireRecordProjection(t, p, 6, 1, "22") // Same absolute value converges after silence.
	manual := func() error { return room.PublishRecordProjectionNow(t.Context()) }
	advanceRecordControl(t, room, manual, manual)
	requireRecordProjection(t, p, 7, 1, "22")
	advanceTest(t, room, 1)
	if p.queuedReliable() != 0 || p.recordProjection.Load() != nil {
		t.Fatal("manual coalescing changed the reliable or automatic projection schedule")
	}
	advanceTest(t, room, 1)
	requireRecordProjection(t, p, 9, 1, "22")
}

func TestRecordProjectionInheritsManualRecordPublication(t *testing.T) {
	room, world := newProjectionTestRoom(t, 0, 0, nil)
	world.records = []RoomRecord{projectionRecord("angle", "12")}
	p, _ := joinTest(t, room, 1, "observer", nil)
	world.records[0].Data = []byte("15")
	advanceTest(t, room, 1)
	if p.queuedReliable() != 0 || p.recordProjection.Load() != nil {
		t.Fatal("paused reliable cadence did not stop inherited projection")
	}
	advanceRecordControl(t, room, func() error { return room.PublishRecordsNow(t.Context()) })
	requireRecordProjection(t, p, 3, 1, "15")
	advanceTest(t, room, 1)
	if p.queuedReliable() != 0 || p.recordProjection.Load() != nil {
		t.Fatal("one-shot reliable publication started automatic projection")
	}
}

func TestRecordProjectionReanchorsEqualDataAfterRecreationAndScopeChange(t *testing.T) {
	room, world := newProjectionTestRoom(t, 3, 1, nil)
	global := projectionRecord("angle", "12")
	world.records = []RoomRecord{global}
	p, _ := joinTest(t, room, 1, "observer", nil)
	advanceTest(t, room, 1)
	requireRecordProjection(t, p, 2, 1, "12")
	world.records = nil
	advanceTest(t, room, 1)
	removal := recvTest(t, p).GetRecords()
	if len(removal.GetRemoved()) != 1 || removal.Removed[0].Id != global.ID || p.recordProjection.Load() != nil {
		t.Fatalf("missing removal or published stale fast record: %v", removal)
	}
	world.records = []RoomRecord{global}
	advanceTest(t, room, 2)
	if p.recordProjection.Load() != nil {
		t.Fatal("recreated field was projected before a reliable add")
	}
	advanceTest(t, room, 1)
	checkCadencePatch(t, p, 6, "12")
	requireRecordProjection(t, p, 6, 6, "12")

	// The key and data remain the same even when switched from global to regional
	// storage and then explicitly reincarnated on the same cell.
	world.records = nil
	world.changes = []RegionChange{{Record: global, X: 1}}
	advanceTest(t, room, 1)
	if p.recordProjection.Load() != nil {
		t.Fatal("a regional generation used the retired global anchor")
	}
	world.changes = nil
	advanceTest(t, room, 2)
	checkCadencePatch(t, p, 9, "12")
	requireRecordProjection(t, p, 9, 9, "12")
	global.Incarnation = 2
	world.changes = []RegionChange{{Record: global, X: 1}}
	advanceTest(t, room, 1)
	if p.recordProjection.Load() != nil {
		t.Fatal("new incarnation used the retired anchor")
	}
	world.changes = nil
	advanceTest(t, room, 2)
	checkCadencePatch(t, p, 12, "12")
	requireRecordProjection(t, p, 12, 12, "12")
}

func TestRecordProjectionChecksCurrentAOIOwnerAndPolicy(t *testing.T) {
	allow := true
	room, world := newProjectionTestRoom(t, 4, 1, func(ActorState, RoomRecord) bool { return allow })
	regional := RegionChange{Record: projectionRecord("angle", "8"), X: 1}
	world.changes = []RegionChange{regional}
	first, _ := joinTest(t, room, 1, "near", nil)
	world.changes = nil
	second, _ := joinTest(t, room, 2, "far", nil)
	if first.recordProjection.Load() == nil || second.recordProjection.Load() != nil {
		t.Fatal("projection was not scoped to the first seat")
	}
	world.positions[1] = 21
	advanceTest(t, room, 1)
	if first.recordProjection.Load() != nil || first.queuedReliable() != 0 {
		t.Fatal("current AOI must override a retained reliable anchor")
	}
	world.positions[1] = 1
	regional.Record.Owner = 2
	world.changes = []RegionChange{regional}
	advanceTest(t, room, 1)
	if removal := recvTest(t, first).GetRecords(); len(removal.GetRemoved()) != 1 || first.recordProjection.Load() != nil {
		t.Fatalf("private record escaped to its prior audience: %v", removal)
	}
	world.positions[2] = 1
	world.changes = nil
	advanceTest(t, room, 3)
	if second.recordProjection.Load() != nil {
		t.Fatal("entering the AOI must wait for a reliable seed")
	}
	advanceTest(t, room, 1)
	checkCadencePatch(t, second, 8, "8")
	requireRecordProjection(t, second, 8, 8, "8")
	allow = false
	advanceTest(t, room, 1)
	if second.recordProjection.Load() != nil || second.queuedReliable() != 0 {
		t.Fatal("current per-seat policy must override a retained reliable anchor")
	}
}

func TestRecordProjectionWaitsForPagesAndRotatesByteBudget(t *testing.T) {
	room, world := newProjectionTestRoom(t, 1, 1, nil)
	const records = 300
	value := []byte(`"` + strings.Repeat("x", 1000) + `"`)
	for i := range records {
		world.records = append(world.records, RoomRecord{Collection: "fixtures", ID: fmt.Sprintf("object-%03d.label", i), Data: value})
	}
	p, welcome := joinTest(t, room, 1, "observer", nil)
	if !welcome.RecordBaselinePending {
		t.Fatal("expected a multi-page reliable baseline")
	}
	for room.seats[1].recordTransfer != nil {
		if p.recordProjection.Load() != nil {
			t.Fatal("pending reliable view sent premature projection")
		}
		for len(p.pages) > 0 {
			recvTest(t, p)
		}
		advanceTest(t, room, 1)
	}
	seen := make(map[string]bool)
	for range records {
		// The transport polls only every second projection tick. Rebuilding
		// a pending window must update its source tick without skipping keys.
		advanceTest(t, room, 1)
		packet := takeRecordProjection(t, p)
		if packet.GetTick() != uint64(room.tick) {
			t.Fatalf("slow poll received stale data from tick %d at tick %d", packet.GetTick(), room.tick)
		}
		for _, item := range packet.GetItems() {
			if item.AnchorTick != 1 || !bytes.Equal(item.Data, value) {
				t.Fatalf("projected value used a post-baseline anchor or wrong payload: %v", item.Key)
			}
			seen[item.Key.Id] = true
		}
		if len(seen) == records {
			return
		}
		advanceTest(t, room, 1)
	}
	t.Fatalf("only %d/%d fields were rotated into the projection budget", len(seen), records)
}

func TestProjectedFieldValidatesRawScalarAndBoundIncarnation(t *testing.T) {
	room, world := newProjectionTestRoom(t, 1, 1, nil)
	world.records = []RoomRecord{projectionRecord("angle", `"wrong type"`)}
	if err := room.advance(t.Context()); err == nil || !strings.Contains(err.Error(), "requires a valid float64 scalar") || room.tick != 0 {
		t.Fatalf("invalid projected scalar was committed at %d: %v", room.tick, err)
	}
	for _, value := range []string{`"\ud800"`, `"\udfff"`, `"\ud800x"`, `"\ud800\u0000"`} {
		if validProjectionScalar([]byte(value), "string") {
			t.Fatalf("invalid Unicode accepted: %s", value)
		}
	}
	for _, value := range []string{`"\ud800\udc00"`, `"\udbff\udfff\n\u706b"`, `"\\ud800\/"`, `"远门😀"`} {
		if !validProjectionScalar([]byte(value), "string") {
			t.Fatalf("valid JSON text rejected: %s", value)
		}
	}
	schema, err := ParseStateSchema([]byte(projectionTestSchema))
	if err != nil {
		t.Fatal(err)
	}
	state := &struct {
		Angle float64
		Live  bool
		Label *string
	}{Angle: 17}
	bound, err := schema.Bind("north.gate", 0, state)
	if err != nil {
		t.Fatal(err)
	}
	initial, err := bound.AppendRegionChanges(nil, 0, 0, 0)
	if err != nil || len(initial) != 2 {
		t.Fatalf("initial region projection returned %v with error %v", initial, err)
	}
	bound.SetIncarnation(7)
	next, err := bound.AppendRegionChanges(nil, 0, 0, 0)
	if err != nil || len(next) != 2 || next[0].Record.Incarnation != 7 || !bytes.Equal(initial[0].Record.Data, next[0].Record.Data) {
		t.Fatalf("same-value reincarnation returned %v with error %v", next, err)
	}
}

type replayedProjectionWorld struct{ *testWorld }

func (w *replayedProjectionWorld) InitialFrame() (Frame, error) {
	frame, err := w.testWorld.InitialFrame()
	frame.Records = []RoomRecord{projectionRecord("angle", "6")}
	return frame, err
}

func (w *replayedProjectionWorld) Step(input TickInput, history History) (Frame, error) {
	old, _, found := history.(RecordHistory).RecordAt(input.Tick-1, "fixtures", "north.gate.angle")
	if !found || old.projectionGeneration != 0 {
		return Frame{}, fmt.Errorf("history leaked or missed projected record: %v", old)
	}
	frame, err := w.testWorld.Step(input, history)
	old.Data = []byte(fmt.Sprint(input.Tick + 6))
	old.Incarnation = uint64(input.Tick / 3)
	frame.Records = []RoomRecord{old}
	return frame, err
}

func TestProjectionGenerationDoesNotChangeAuthorityReplay(t *testing.T) {
	schema, err := ParseStateSchema([]byte(projectionTestSchema))
	if err != nil {
		t.Fatal(err)
	}
	factory := func([]byte) (World, error) {
		return &replayedProjectionWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)}}, nil
	}
	var journal bytes.Buffer
	room, err := newRoom("projection-replay", RoomOptions{Config: DefaultRoomConfig(), StateSchemas: []*StateSchema{schema},
		NewWorld: factory, Ruleset: "test/v1", Record: &journal})
	if err != nil {
		t.Fatal(err)
	}
	advanceTest(t, room, 5)
	room.finish(nil)
	if tick, err := Replay(bytes.NewReader(journal.Bytes()), factory, nil); err != nil || tick != 5 {
		t.Fatalf("replay did not reproduce authority history: tick %d, %v", tick, err)
	}
}
