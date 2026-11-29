package netcode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

const checkpointGraphDefinition = `{"version":1,"collection":"gate.graph","root":"gate","types":{
	"gate":[{"name":"open","type":"bool"}]}}`

type checkpointGraphGate struct {
	ID   string
	Open bool
}

type checkpointGraphInput struct {
	Open bool
	Hold bool
	Hide bool
	X    int32
}

type checkpointGraphWorldState struct {
	Players       map[ActorID]ActorState
	Awake         bool
	PublishedOpen bool
	PublishedX    int32
	Desired       checkpointGraphInput
}

type checkpointGraphWorld struct {
	authority checkpointGraphWorldState
	regional  checkpointGraphGate
	personal  checkpointGraphGate
	gate      *BoundStateGraph
	private   *BoundStateGraph
	diverge   bool
}

func newCheckpointGraphWorld(schema *StateGraph, diverge bool) (*checkpointGraphWorld, error) {
	w := &checkpointGraphWorld{authority: checkpointGraphWorldState{Players: make(map[ActorID]ActorState)},
		regional: checkpointGraphGate{ID: "door"}, personal: checkpointGraphGate{ID: "self"}, diverge: diverge}
	var err error
	if w.gate, err = schema.Bind(0, &w.regional); err != nil {
		return nil, err
	}
	if w.private, err = schema.Bind(1, &w.personal); err != nil {
		return nil, err
	}
	return w, nil
}

func (*checkpointGraphWorld) TickRate() uint32 { return 60 }
func (*checkpointGraphWorld) Close() error     { return nil }
func (*checkpointGraphWorld) RecordGrid() RecordGrid {
	return RecordGrid{CellSize: 10, IdleGraceTicks: 2}
}
func (*checkpointGraphWorld) ChunkExists(cell ChunkID) bool { return cell == ChunkID{} }

func (w *checkpointGraphWorld) SaveReplayState() ([]byte, error) { return json.Marshal(w.authority) }

func (w *checkpointGraphWorld) RestoreReplayState(data []byte) error {
	if err := json.Unmarshal(data, &w.authority); err != nil {
		return err
	}
	if w.diverge {
		w.authority.PublishedOpen = !w.authority.PublishedOpen
	}
	w.regional.Open = w.authority.PublishedOpen
	if w.authority.Awake {
		_, err := w.gate.AppendRegionChanges(nil, 0, w.authority.PublishedX, 0)
		return err
	}
	return nil
}

func (w *checkpointGraphWorld) persistentView() (Frame, error) {
	frame := Frame{Actors: make([]ActorState, 0, len(w.authority.Players))}
	for _, actor := range w.authority.Players {
		frame.Actors = append(frame.Actors, actor)
	}
	if len(w.authority.Players) != 0 && !w.authority.Desired.Hide {
		w.personal.Open = w.authority.Desired.Open
		records, err := w.private.AppendRecords(nil)
		if err != nil {
			return Frame{}, err
		}
		frame.Records = records
	}
	return frame, nil
}

func (w *checkpointGraphWorld) InitialFrame() (Frame, error) {
	frame, err := w.persistentView()
	if err != nil || !w.authority.Awake {
		return frame, err
	}
	records, err := w.gate.AppendRecords(nil)
	for _, record := range records {
		frame.RegionChanges = append(frame.RegionChanges, RegionChange{Record: record, X: w.authority.PublishedX})
	}
	return frame, err
}

func (w *checkpointGraphWorld) Step(input TickInput, _ History) (Frame, error) {
	for _, change := range input.Seats {
		if change.Join {
			w.authority.Players[change.Actor] = ActorState{ID: change.Actor, X: int32(change.Actor-1) * 20, MoveUnitsPerTick: 10}
		} else {
			delete(w.authority.Players, change.Actor)
		}
	}
	for _, player := range input.Players {
		actor := w.authority.Players[player.Actor]
		actor.X += player.Move.X * 10
		w.authority.Players[player.Actor] = actor
	}
	for _, chunk := range input.ChunkChanges {
		if !w.ChunkExists(chunk.Cell) || chunk.Awake == w.authority.Awake {
			return Frame{}, errors.New("duplicate or invalid saved chunk transition")
		}
		w.authority.Awake = chunk.Awake
	}
	if input.WorldState != nil {
		var desired checkpointGraphInput
		if err := json.Unmarshal(input.WorldState.Data, &desired); err != nil {
			return Frame{}, err
		}
		w.authority.Desired = desired
	}
	frame, err := w.persistentView()
	if err != nil {
		return Frame{}, err
	}
	frame.CommandApplied = make([]bool, len(input.Commands))
	if input.WorldState != nil {
		frame.Events = []WorldEvent{{Kind: 1, Area: &EventPosition{}, AfterRecords: true}}
	}
	if !w.authority.Awake {
		frame.RegionChanges = w.gate.RemoveRegionRecords(nil)
		return frame, nil
	}
	if !w.authority.Desired.Hold {
		w.authority.PublishedOpen = w.authority.Desired.Open
		w.authority.PublishedX = w.authority.Desired.X
	}
	w.regional.Open = w.authority.PublishedOpen
	frame.RegionChanges, err = w.gate.AppendRegionChanges(nil, 0, w.authority.PublishedX, 0)
	return frame, err
}

func TestStateGraphCheckpointRestoresCommittedProjectionAndPendingChange(t *testing.T) {
	schema, err := ParseStateGraph([]byte(checkpointGraphDefinition))
	if err != nil {
		t.Fatal(err)
	}
	factory := func([]byte) (World, error) { return newCheckpointGraphWorld(schema, false) }
	var captured []byte
	var priorTick Tick
	opts := RoomOptions{Config: DefaultRoomConfig(), Ruleset: "graph-checkpoint", NewWorld: factory,
		StateGraphs: []*StateGraph{schema}, Recovery: &RoomRecovery{Authority: "source"}}
	opts.Config.RewindTicks = 4
	opts.CommitEvents = func(_ context.Context, batch RoomEvents) error {
		if batch.Tick != priorTick+1 {
			t.Fatalf("checkpoint callback tick = %d, prior tick = %d", batch.Tick, priorTick)
		}
		image, err := batch.ResultCheckpoint()
		if err != nil {
			return err
		}
		if image.Authority != "source" {
			t.Fatal("result image omitted the current lease authority")
		}
		captured = image.Data
		return errors.New("fixture discards original authority after storing the result")
	}
	source, err := newRoom("graph-recovery", opts)
	if err != nil {
		t.Fatal(err)
	}
	defer source.finish(nil)
	near, first := joinTest(t, source, 1, "near", nil)
	_, second := joinTest(t, source, 2, "far", nil)
	if len(second.Records) != 0 || len(first.Records) != 2 {
		t.Fatalf("incorrect initial graph visibility: %v / %v", first, second)
	}
	if patch := recvTest(t, near).GetRecords(); len(patch.GetUpserts()) != 2 {
		t.Fatalf("initial regional graph was not published: %v", patch)
	}
	priorTick = source.tick
	if err := source.OfferWorldState(5, []byte(`{"Open":true,"Hold":true}`)); err != nil {
		t.Fatal(err)
	}
	if err := source.advance(t.Context()); err == nil || len(captured) == 0 || source.tick != priorTick || near.queuedReliable() != 0 {
		t.Fatalf("result image escaped before publication: err=%v, captured=%d, tick=%d, queued=%d", err, len(captured), source.tick, near.queuedReliable())
	}
	decoded, err := decodeRoomCheckpoint(captured)
	if err != nil {
		t.Fatal(err)
	}
	point := decoded.Simulation.History[len(decoded.Simulation.History)-1]
	if len(point.RecordUpserts) != 1 || point.RecordUpserts[0].ID != "self.self.open" || len(point.RegionChanges) != 0 {
		t.Fatalf("capture repeated unchanged records or published a deferred root: %+v", point)
	}

	var replay bytes.Buffer
	opts.CommitEvents, opts.Record, opts.Recovery = nil, &replay, &RoomRecovery{Checkpoint: captured}
	wrongSchema, err := ParseStateGraph(bytes.ReplaceAll([]byte(checkpointGraphDefinition), []byte(`"bool"`), []byte(`"string"`)))
	if err != nil {
		t.Fatal(err)
	}
	mismatch := opts
	mismatch.StateGraphs = []*StateGraph{wrongSchema}
	if room, err := newRoom(source.name, mismatch); err == nil {
		room.finish(nil)
		t.Fatal("restored a checkpoint with a mismatched graph declaration")
	}
	mismatch = opts
	mismatch.NewWorld = func([]byte) (World, error) { return newCheckpointGraphWorld(schema, true) }
	if room, err := newRoom(source.name, mismatch); err == nil {
		room.finish(nil)
		t.Fatal("restored a room whose published regional graph differs from the image")
	}
	recovered, err := newRoom(source.name, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if !recovered.Closed() {
			recovered.finish(nil)
		}
	}()
	assertGraphRecord := func(tick Tick, key, value string) {
		t.Helper()
		record, actual, found := recovered.HistoricalRecord(tick, "gate.graph", key)
		if actual != tick || found != (value != "") || string(record.Data) != value {
			t.Fatalf("at tick %d, %s = %q (sample=%d present=%t), want %q", tick, key, record.Data, actual, found, value)
		}
	}
	assertGraphRecord(priorTick-1, "door.door.open", "")
	assertGraphRecord(priorTick, "door.door.open", "false")
	assertGraphRecord(priorTick+1, "door.door.open", "false")
	assertGraphRecord(priorTick, "self.self.open", "false")
	assertGraphRecord(priorTick+1, "self.self.open", "true")
	if err := recovered.OfferWorldState(4, []byte("stale revision must never be decoded")); err != nil {
		t.Fatal(err)
	}
	newNear, nearBaseline := joinTest(t, recovered, 3, "", first.ResumeToken)
	newFar, farBaseline := joinTest(t, recovered, 4, "", second.ResumeToken)
	if nearBaseline.ActorId != first.ActorId || nearBaseline.Baseline.Epoch != first.Baseline.Epoch ||
		len(nearBaseline.Records) != 4 || len(farBaseline.Records) != 0 || newNear.queuedReliable() != 0 {
		t.Fatalf("replacement exposed an invalid AOI/private baseline or repeated effects: %v / %v", nearBaseline, farBaseline)
	}
	if err := recovered.OfferWorldState(6, []byte(`{"Open":true}`)); err != nil {
		t.Fatal(err)
	}
	advanceTest(t, recovered, 1)
	var patch *wire.RecordPatch
	var event *wire.Events
	for newNear.queuedReliable() != 0 {
		packet := recvTest(t, newNear)
		if packet.GetRecords() != nil {
			patch = packet.GetRecords()
		} else if packet.GetEvents() != nil {
			event = packet.GetEvents()
		} else {
			t.Fatalf("unexpected deferred graph packet: %v", packet)
		}
	}
	if patch.GetMoreParts() || len(patch.GetUpserts()) != 1 || patch.Upserts[0].Key.Id != "door.door.open" ||
		string(patch.Upserts[0].Data) != "true" || newNear.queuedReliable() != 0 || newFar.queuedReliable() != 0 {
		t.Fatalf("the deferred field failed to publish exactly once in AOI: %v; associated event: %v", patch, event)
	}
	checkRecordEventBatch(t, event, uint64(recovered.tick), patch.Tick, true, []uint32{1}, []uint32{0})
	openTick := recovered.tick
	assertGraphRecord(openTick, "door.door.open", "true")
	if err := recovered.OfferWorldState(7, []byte(`{"Open":true,"Hide":true,"X":3}`)); err != nil {
		t.Fatal(err)
	}
	advanceTest(t, recovered, 1)
	assertGraphRecord(recovered.tick, "self.self.open", "")
	image, err := recovered.captureCheckpoint()
	if err != nil {
		t.Fatal(err)
	}
	recovered.finish(nil)
	rules := ReplayRulesets{opts.Ruleset: factory}
	report, err := rules.Verify(bytes.NewReader(replay.Bytes()), func(tick Tick, frame Frame) error {
		if tick == priorTick+1 && (frame.RegionGrid == nil || len(frame.RegionChanges) != 2) {
			t.Fatalf("continued replay omitted initial regional state: %+v", frame)
		}
		return nil
	}, false)
	if err != nil || !report.Complete || report.FirstTick != priorTick+1 || report.LastTick <= openTick {
		t.Fatalf("continued recovery journal diverged: %+v, %v", report, err)
	}
	index, err := BuildReplayIndex(bytes.NewReader(replay.Bytes()), int64(replay.Len()), rules, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := index.ReadRange(openTick, report.LastTick, nil); err != nil {
		t.Fatal(err)
	}
	opts.Record, opts.Recovery = nil, &RoomRecovery{Checkpoint: image}
	afterClear, err := newRoom(source.name, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer afterClear.finish(nil)
	if _, _, present := afterClear.HistoricalRecord(report.LastTick, "gate.graph", "self.self.open"); present {
		t.Fatal("a removed global graph returned on a second restore")
	}
	for tick, x := range map[Tick]int32{openTick: 0, report.LastTick: 3} {
		change, sampled, present := afterClear.HistoricalRegion(tick, "gate.graph", "door.door.open")
		if !present || sampled != tick || change.X != x {
			t.Fatalf("same-cell placement at tick %d: %+v / %d / %t", tick, change, sampled, present)
		}
	}
}

func TestStateGraphCheckpointContinuesQueuedChunkWake(t *testing.T) {
	schema, err := ParseStateGraph([]byte(checkpointGraphDefinition))
	if err != nil {
		t.Fatal(err)
	}
	opts := RoomOptions{Config: DefaultRoomConfig(), Ruleset: "chunk-graph-checkpoint", StateGraphs: []*StateGraph{schema},
		NewWorld: func([]byte) (World, error) { return newCheckpointGraphWorld(schema, false) }, Recovery: &RoomRecovery{}}
	original, err := newRoom("graph-wake", opts)
	if err != nil {
		t.Fatal(err)
	}
	defer original.finish(nil)
	_, welcome := joinTest(t, original, 1, "near", nil)
	if !slices.Equal(original.nextChunks, []ChunkChange{{Awake: true}}) {
		t.Fatalf("fixture did not capture a queued wake: %v", original.nextChunks)
	}
	image, err := original.captureCheckpoint()
	if err != nil {
		t.Fatal(err)
	}
	opts.Recovery.Checkpoint = image
	room, err := newRoom(original.name, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer room.finish(nil)
	p, baseline := joinTest(t, room, 2, "", welcome.ResumeToken)
	if len(baseline.Records) != 4 || len(room.nextChunks) != 0 {
		t.Fatalf("resumed world failed to apply one chunk wake: %v / %v", baseline.Records, room.nextChunks)
	}
	room.seats[ActorID(welcome.ActorId)].move = Direction{X: 1}
	advanceTest(t, room, 1)
	departure := recvTest(t, p).GetRecords()
	if len(departure.GetRemoved()) != 2 || room.chunkActivity.deadline[regionCell{}] != room.tick+2 {
		t.Fatalf("AOI and idle grace were not restored: %v / %v", departure, room.chunkActivity.deadline)
	}
	image, err = room.captureCheckpoint()
	if err != nil {
		t.Fatal(err)
	}
	opts.Recovery.Checkpoint = image
	retiring, err := newRoom(original.name, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer retiring.finish(nil)
	joinTest(t, retiring, 3, "", welcome.ResumeToken)
	advanceTest(t, retiring, 1)
	if !slices.Equal(retiring.nextChunks, []ChunkChange{{Awake: false}}) {
		t.Fatalf("restored grace did not schedule a single sleep: %v", retiring.nextChunks)
	}
	advanceTest(t, retiring, 1)
	if _, _, present := retiring.HistoricalRegion(retiring.tick, "gate.graph", "door.door.open"); present {
		t.Fatal("sleep retained a retired graph in the regional index")
	}
}
