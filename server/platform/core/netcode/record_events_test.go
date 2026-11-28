package netcode

import (
	"bytes"
	"fmt"
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

type recordEventWorld struct {
	*testWorld
	records   []RoomRecord
	events    []WorldEvent
	positions map[ActorID]int32
}

func (*recordEventWorld) RecordGrid() RecordGrid {
	return RecordGrid{CellSize: 10, Radius: 0, SpatialActors: true}
}

func (w *recordEventWorld) Step(input TickInput, history History) (Frame, error) {
	frame, err := w.testWorld.Step(input, history)
	frame.Records = w.records
	frame.Events = w.events
	for i := range frame.Actors {
		actor := &frame.Actors[i]
		if x, found := w.positions[actor.ID]; found {
			actor.X = x
		}
	}
	return frame, err
}

func newRecordEventRoom(t *testing.T) (*Room, *recordEventWorld) {
	t.Helper()
	world := &recordEventWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)},
		positions: map[ActorID]int32{1: 1, 2: 1}}
	room, err := newRoom("record-events", RoomOptions{Config: DefaultRoomConfig(), NewWorld: func([]byte) (World, error) { return world, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.finish(nil) })
	return room, world
}

func recordEventBulkView() []RoomRecord {
	var records []RoomRecord
	for i := range 140 {
		records = append(records, RoomRecord{Collection: "plots", ID: fmt.Sprintf("plot-%03d", i), Data: bytes.Repeat([]byte{1}, 1024)})
	}
	return records
}

func checkRecordEventBatch(t *testing.T, batch *wire.Events, tick, revision uint64, fenced bool, kinds, indices []uint32) {
	t.Helper()
	var gotKinds, gotIndices []uint32
	for _, item := range batch.GetItems() {
		gotKinds = append(gotKinds, item.Kind)
		gotIndices = append(gotIndices, item.Index)
	}
	if batch == nil || batch.Tick != tick || (batch.AfterRecordsTick != nil) != fenced ||
		batch.GetAfterRecordsTick() != revision || !slices.Equal(gotKinds, kinds) || !slices.Equal(gotIndices, indices) {
		t.Fatalf("expected tick %d revision %d kinds %v indices %v, got %v", tick, revision, kinds, indices, batch)
	}
}

func TestRecordEventsWaitForMultipartAndCoalescedViews(t *testing.T) {
	room, world := newRecordEventRoom(t)
	p, welcome := joinTest(t, room, 1, "nearby", nil)
	if welcome.RecordBaselinePending {
		t.Fatal("empty initial view was deferred")
	}

	world.records = recordEventBulkView()
	world.events = []WorldEvent{{Kind: 1}, {Kind: 2, AfterRecords: true}, {Kind: 3}}
	advanceTest(t, room, 1)
	checkRecordEventBatch(t, recvTest(t, p).GetEvents(), 2, 0, false, []uint32{1, 3}, []uint32{0, 2})
	if len(p.pages) != recordBurst || room.seats[1].recordsThrough != 1 {
		t.Fatal("the pending record view became an eligible fence")
	}
	world.records[0].Data = []byte("intermediate")
	world.events = []WorldEvent{{Kind: 4, AfterRecords: true}, {Kind: 5}}
	enqueue(t, room, p, "", &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{Epoch: room.epoch, Sequence: 1, Kind: 9}}})
	advanceTest(t, room, 1)
	if result := recvTest(t, p).GetResult(); result.GetSequence() != 1 {
		t.Fatalf("record pagination delayed an unrelated result: %v", result)
	}
	checkRecordEventBatch(t, recvTest(t, p).GetEvents(), 3, 0, false, []uint32{5}, []uint32{1})
	if snapshot := p.snapshot.Load(); snapshot == nil {
		t.Fatal("record pagination delayed an unrelated snapshot")
	}
	world.records[0].Data = []byte("final")
	world.events = []WorldEvent{{Kind: 6, AfterRecords: true}}
	advanceTest(t, room, 1)
	for part := range recordBurst {
		patch := recvTest(t, p).GetRecords()
		if patch == nil || patch.Tick != 2 || int(patch.PartIndex) != part || !patch.MoreParts {
			t.Fatalf("part %d of the initial transfer: %v", part, patch)
		}
	}
	world.events = nil
	advanceTest(t, room, 1)
	for {
		part := recvTest(t, p).GetRecords()
		if part == nil || part.Tick != 2 {
			t.Fatalf("expected remainder of initial transfer, got %v", part)
		}
		if !part.MoreParts {
			break
		}
	}
	checkRecordEventBatch(t, recvTest(t, p).GetEvents(), 2, 2, true, []uint32{2}, []uint32{1})
	if p.queuedReliable() != 0 {
		t.Fatal("newer effects unexpectedly used an old record revision")
	}

	advanceTest(t, room, 1)
	patch := recvTest(t, p).GetRecords()
	if patch == nil || patch.Tick != 6 || patch.MoreParts || len(patch.Upserts) != 1 || string(patch.Upserts[0].Data) != "final" {
		t.Fatalf("expected coalesced record patch, got %v", patch)
	}
	checkRecordEventBatch(t, recvTest(t, p).GetEvents(), 3, 6, true, []uint32{4}, []uint32{0})
	checkRecordEventBatch(t, recvTest(t, p).GetEvents(), 4, 6, true, []uint32{6}, []uint32{0})

	world.events = []WorldEvent{{Kind: 7, AfterRecords: true}}
	advanceTest(t, room, 1)
	checkRecordEventBatch(t, recvTest(t, p).GetEvents(), 7, 6, true, []uint32{7}, []uint32{0})
	if p.queuedReliable() != 0 || room.seats[1].recordEvents.bytes != 0 {
		t.Fatal("no-diff event sent an empty patch or retained a pending batch")
	}
}

func TestRecordEventsDoNotReplayAfterLeavingInterestOrReconnecting(t *testing.T) {
	room, world := newRecordEventRoom(t)
	first, firstWelcome := joinTest(t, room, 1, "first", nil)
	second, _ := joinTest(t, room, 2, "second", nil)
	world.records = recordEventBulkView()
	world.events = []WorldEvent{{Kind: 1, AfterRecords: true, Area: &EventPosition{X: 1}}, {Kind: 2, AfterRecords: true}}
	advanceTest(t, room, 1) // Both seats share the same scope when the events are emitted.
	world.events = nil
	world.positions[1] = 21
	advanceTest(t, room, 1)
	world.positions[1] = 1
	advanceTest(t, room, 1)

	for _, p := range []*peer{first, second} {
		for range recordBurst {
			if patch := recvTest(t, p).GetRecords(); patch == nil || !patch.MoreParts {
				t.Fatalf("unexpected early record commit or effect: %v", patch)
			}
		}
	}
	advanceTest(t, room, 1)
	for i, p := range []*peer{first, second} {
		for {
			patch := recvTest(t, p).GetRecords()
			if patch == nil || patch.Tick != 3 {
				t.Fatalf("unexpected record page before effect: %v", patch)
			}
			if !patch.MoreParts {
				break
			}
		}
		if i == 0 {
			checkRecordEventBatch(t, recvTest(t, p).GetEvents(), 3, 3, true, []uint32{2}, []uint32{1})
		} else {
			checkRecordEventBatch(t, recvTest(t, p).GetEvents(), 3, 3, true, []uint32{1, 2}, []uint32{0, 1})
		}
	}

	for i := range world.records {
		world.records[i].Data = bytes.Repeat([]byte{2}, 1024)
	}
	world.events = []WorldEvent{{Kind: 3, AfterRecords: true}}
	advanceTest(t, room, 1)
	if len(room.seats[1].recordEvents.batches) != 1 {
		t.Fatal("expected the event to be pending at disconnect")
	}
	world.events = nil
	resumed, welcome := joinTest(t, room, 3, "", firstWelcome.ResumeToken)
	if welcome.ActorId != firstWelcome.ActorId || !welcome.RecordBaselinePending {
		t.Fatal("reconnect failed to establish the intended record baseline")
	}
	committed := false
	for range 12 {
		if len(resumed.pages) == 0 {
			advanceTest(t, room, 1)
		}
		patch := recvTest(t, resumed).GetRecords()
		if patch == nil || patch.Tick != welcome.Baseline.Tick {
			t.Fatalf("unexpected record revision or historical event on reconnect: %v", patch)
		}
		if !patch.MoreParts {
			committed = true
			break
		}
	}
	if !committed || resumed.queuedReliable() != 0 || len(room.seats[1].recordEvents.batches) != 0 {
		t.Fatal("reconnect retained transient events")
	}
}

func TestRecordEventBacklogFailsOnlyStalledConnection(t *testing.T) {
	room, world := newRecordEventRoom(t)
	stalled, _ := joinTest(t, room, 1, "stalled", nil)
	active, _ := joinTest(t, room, 2, "active", nil)
	world.records = recordEventBulkView()
	advanceTest(t, room, 1) // Saturate the stalled mailbox with real record pages.
	world.records = nil     // No repeated allocation of the held view.
	world.events = []WorldEvent{{Kind: 1, AfterRecords: true}}
	for range maxPendingRecordEventBatches + 1 {
		for active.queuedReliable() != 0 {
			recvTest(t, active)
		}
		advanceTest(t, room, 1)
	}
	if !stalled.stop.Load() || active.stop.Load() || room.Closed() {
		t.Fatal("a slow fenced peer was not isolated from a healthy peer and its room")
	}
	if fail := recvTest(t, stalled).GetFailure(); fail.GetCode() != wire.FailureCode_FAILURE_CODE_OVERLOADED {
		t.Fatalf("wrong failure when state-dependent events exceed their backlog: %v", fail)
	}
	if n := len(room.seats[1].recordEvents.batches); n != maxPendingRecordEventBatches {
		t.Fatalf("pending batch bound changed: %d", n)
	}
	advanceTest(t, room, 1)
	if room.seats[1].peer != nil || room.seats[1].recordEvents.bytes != 0 {
		t.Fatal("disconnect did not release state-dependent events")
	}
	queue := recordEventQueue{}
	if !queue.push(recordEventBatch{bytes: maxPendingRecordEventBytes}) || queue.push(recordEventBatch{bytes: 1}) {
		t.Fatal("pending byte bound was not enforced")
	}
}
