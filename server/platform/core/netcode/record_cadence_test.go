package netcode

import (
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

func newRecordCadenceRoom(t *testing.T, interval uint32) (*Room, *recordEventWorld) {
	t.Helper()
	config := DefaultRoomConfig()
	config.RecordIntervalTicks = interval
	config.SnapshotIntervalTicks = 2
	world := &recordEventWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)},
		positions: map[ActorID]int32{1: 1, 2: 21}}
	room, err := newRoom("record-cadence", RoomOptions{Config: config, NewWorld: func([]byte) (World, error) { return world, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.finish(nil) })
	return room, world
}

func advanceRecordControl(t *testing.T, room *Room, controls ...func() error) {
	t.Helper()
	results := make(chan error, len(controls))
	for _, control := range controls {
		go func() { results <- control() }()
	}
	waitForRoomCondition(t, func() bool { return len(room.control) == len(controls) }, "queue record controls")
	advanceTest(t, room, 1)
	for range controls {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
}

func setCadenceRecord(world *recordEventWorld, value string) {
	world.records = []RoomRecord{{Collection: "plots", ID: "status", Data: []byte(value)}}
}

func checkCadencePatch(t *testing.T, p *peer, tick uint64, value string) {
	t.Helper()
	patch := recvTest(t, p).GetRecords()
	if patch.GetTick() != tick || patch.GetPartIndex() != 0 || patch.GetMoreParts() || len(patch.GetUpserts()) != 1 ||
		string(patch.Upserts[0].Data) != value || len(patch.Removed) != 0 {
		t.Fatalf("expected record %q at tick %d, got %v", value, tick, patch)
	}
}

func TestRecordPublicationCadenceAndManualRequests(t *testing.T) {
	room, world := newRecordCadenceRoom(t, 3)
	setCadenceRecord(world, "baseline")
	p, welcome := joinTest(t, room, 1, "first", nil)
	if welcome.RecordBaselinePending || len(welcome.Records) != 1 || string(welcome.Records[0].Data) != "baseline" {
		t.Fatalf("admission did not send the current baseline: %v", welcome)
	}
	setCadenceRecord(world, "first automatic")
	advanceTest(t, room, 1)
	if p.queuedReliable() != 0 {
		t.Fatal("records were published at the snapshot tick")
	}
	advanceTest(t, room, 1)
	checkCadencePatch(t, p, 3, "first automatic")
	setCadenceRecord(world, "manual")
	manual := func() error { return room.PublishRecordsNow(t.Context()) }
	advanceRecordControl(t, room, manual, manual)
	checkCadencePatch(t, p, 4, "manual")
	setCadenceRecord(world, "second automatic")
	advanceTest(t, room, 1)
	if p.queuedReliable() != 0 {
		t.Fatal("manual requests did not coalesce or a record was sent early")
	}
	advanceTest(t, room, 1)
	checkCadencePatch(t, p, 6, "second automatic")

	setCadenceRecord(world, "slower automatic")
	interval := room.config.TicksPerSecond + 1
	advanceRecordControl(t, room, func() error { return room.SetRecordInterval(t.Context(), interval) })
	advanceTest(t, room, int(interval)-1)
	if p.queuedReliable() != 0 {
		t.Fatal("changing the cadence did not reset the periodic deadline")
	}
	advanceTest(t, room, 1)
	checkCadencePatch(t, p, 7+uint64(interval), "slower automatic")
}

func TestRecordPublicationPauseKeepsOtherTrafficAndCurrentBaselines(t *testing.T) {
	room, world := newRecordCadenceRoom(t, 0)
	setCadenceRecord(world, "initial")
	p, welcome := joinTest(t, room, 1, "first", nil)
	setCadenceRecord(world, "while paused")
	world.events = []WorldEvent{{Kind: 1}, {Kind: 2, AfterRecords: true, Area: &EventPosition{X: 1}}, {Kind: 3, AfterRecords: true}}
	enqueue(t, room, p, "", &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{Epoch: room.epoch, Sequence: 1, Kind: 9}}})
	advanceTest(t, room, 1)
	if result := recvTest(t, p).GetResult(); result.GetSequence() != 1 || result.GetTick() != 2 {
		t.Fatalf("paused records blocked the action receipt: %v", result)
	}
	checkRecordEventBatch(t, recvTest(t, p).GetEvents(), 2, 0, false, []uint32{1}, []uint32{0})
	var snapshot wire.Packet
	if data := p.snapshot.Load(); data == nil || proto.Unmarshal(data.data, &snapshot) != nil || snapshot.GetSnapshot().GetTick() != 2 {
		t.Fatalf("paused records blocked the snapshot: %v", snapshot.GetSnapshot())
	}
	if p.queuedReliable() != 0 {
		t.Fatal("paused records published a change or a dependent event")
	}

	world.events = nil
	world.positions[1] = 21 // Leaving interest drops the pending scoped event before the manual publication.
	_, visitor := joinTest(t, room, 2, "second", nil)
	if visitor.RecordBaselinePending || len(visitor.Records) != 1 || string(visitor.Records[0].Data) != "while paused" {
		t.Fatalf("a new connection did not get the current baseline: %v", visitor)
	}
	advanceRecordControl(t, room, func() error { return room.PublishRecordsNow(t.Context()) })
	checkCadencePatch(t, p, 4, "while paused")
	checkRecordEventBatch(t, recvTest(t, p).GetEvents(), 2, 4, true, []uint32{3}, []uint32{2})
	if p.queuedReliable() != 0 {
		t.Fatal("manual publication sent a pending event outside the current area")
	}
	setCadenceRecord(world, "after manual")
	_, resumed := joinTest(t, room, 3, "", welcome.ResumeToken)
	if resumed.ActorId != welcome.ActorId || resumed.RecordBaselinePending || len(resumed.Records) != 1 ||
		string(resumed.Records[0].Data) != "after manual" {
		t.Fatalf("resume did not get the current baseline: %v", resumed)
	}
}

func TestRecordPublicationPauseDrainsAlreadyScheduledViews(t *testing.T) {
	room, world := newRecordCadenceRoom(t, 1)
	p, _ := joinTest(t, room, 1, "first", nil)
	world.records = recordEventBulkView()
	world.events = []WorldEvent{{Kind: 1, AfterRecords: true}}
	advanceTest(t, room, 1)
	if len(p.pages) != recordBurst {
		t.Fatal("the first publication did not fill the record mailbox")
	}
	world.records[0].Data = []byte("already due")
	world.events = []WorldEvent{{Kind: 2, AfterRecords: true}}
	advanceTest(t, room, 1) // The next publication is due, but the first is still in flight.
	world.events = nil
	advanceRecordControl(t, room, func() error { return room.SetRecordInterval(t.Context(), 0) })
	for part := range recordBurst {
		patch := recvTest(t, p).GetRecords()
		if patch.GetTick() != 2 || int(patch.GetPartIndex()) != part || !patch.GetMoreParts() {
			t.Fatalf("unexpected page prefix: %v", patch)
		}
	}
	advanceTest(t, room, 1)
	for part := recordBurst; ; part++ {
		patch := recvTest(t, p).GetRecords()
		if patch.GetTick() != 2 || int(patch.GetPartIndex()) != part {
			t.Fatalf("unexpected continued page: %v", patch)
		}
		if !patch.MoreParts {
			break
		}
	}
	checkRecordEventBatch(t, recvTest(t, p).GetEvents(), 2, 2, true, []uint32{1}, []uint32{0})
	if p.queuedReliable() != 0 {
		t.Fatal("a newer dependent event passed its revision")
	}
	advanceTest(t, room, 1)
	checkCadencePatch(t, p, 6, "already due")
	checkRecordEventBatch(t, recvTest(t, p).GetEvents(), 3, 6, true, []uint32{2}, []uint32{0})
	world.records[0].Data = []byte("not selected")
	advanceTest(t, room, 1)
	if p.queuedReliable() != 0 {
		t.Fatal("paused room continued periodic publication after settling prior revisions")
	}
}
