package netcode

import (
	"fmt"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

type subscriptionTestWorld struct {
	*testWorld
	records []RoomRecord
}

func (w *subscriptionTestWorld) Step(input TickInput, history History) (Frame, error) {
	frame, err := w.testWorld.Step(input, history)
	frame.Records = w.records
	return frame, err
}

func subscribedRoom(t testing.TB, subscriptions map[ActorID]string) (*Room, *subscriptionTestWorld) {
	t.Helper()
	return roomWithRecordView(t, func(receiver ActorState, record RoomRecord) bool {
		return subscriptions[receiver.ID] == record.Collection
	})
}

func roomWithRecordView(t testing.TB, view func(ActorState, RoomRecord) bool) (*Room, *subscriptionTestWorld) {
	t.Helper()
	world := &subscriptionTestWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)}}
	room, err := newRoom("subscriptions", RoomOptions{
		Config:        DefaultRoomConfig(),
		NewWorld:      func([]byte) (World, error) { return world, nil },
		VisibleRecord: view,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.finish(nil) })
	return room, world
}

func TestThirteenthTenFieldDeviceUpdatesVisibleSeat(t *testing.T) {
	room, world := subscribedRoom(t, map[ActorID]string{1: "devices", 2: "other"})
	for i := range 13 {
		for _, field := range []string{"x", "z", "angle", "open", "locked", "uses", "phase", "owner", "target", "cooldown"} {
			world.records = append(world.records, RoomRecord{Collection: "devices", ID: fmt.Sprintf("gate-%02d.%s", i, field), Data: []byte("0")})
		}
	}
	all := world.records
	world.records = all[:120]
	p, welcome := joinTest(t, room, 1, "nearby", nil)
	other, _ := joinTest(t, room, 2, "elsewhere", nil)
	if len(welcome.Records) != 120 {
		t.Fatalf("expected the fields of 12 devices in the baseline, got %d", len(welcome.Records))
	}
	world.records = all
	advanceTest(t, room, 1)
	if patch := recvTest(t, p).GetRecords(); len(patch.GetUpserts()) != 10 || patch.MoreParts || p.stop.Load() {
		t.Fatal("the thirteenth device did not extend the current view")
	}
	if other.stop.Load() || other.queuedReliable() != 0 {
		t.Fatal("out-of-view devices interrupted the other seat")
	}
}

// Exercise production normalization, rewind history, per-seat visibility, diff
// and packet encoding. Drain the peer mailboxes locally to exclude socket I/O.
func BenchmarkRoomFieldPublicationEightSeats(b *testing.B) {
	for _, visible := range []int{16, 120} {
		b.Run(fmt.Sprintf("visible-%d", visible), func(b *testing.B) {
			lastVisible := fmt.Sprintf("field-%03d", visible-1)
			room, world := roomWithRecordView(b, func(_ ActorState, r RoomRecord) bool {
				return r.ID <= lastVisible
			})
			// Keep the world and its changed-field count identical in both cases.
			for i := range 128 {
				world.records = append(world.records, RoomRecord{Collection: "devices", ID: fmt.Sprintf("field-%03d", i), Data: []byte("0")})
			}
			var peers [8]*peer
			for i := range peers {
				p, welcome := joinTest(b, room, Connection(i+1), fmt.Sprint("player-", i), nil)
				if len(welcome.Records) != visible {
					b.Fatalf("got %d visible fields, want %d", len(welcome.Records), visible)
				}
				peers[i] = p
			}
			values := [2][]byte{[]byte("1"), []byte("0")}
			next := 0
			b.ReportAllocs()
			for b.Loop() {
				world.records[0].Data = values[next]
				next ^= 1
				if err := room.advance(b.Context()); err != nil {
					b.Fatal(err)
				}
				for _, p := range peers {
					select {
					case <-p.pages:
					default:
						b.Fatal("seat missed its field change")
					}
					p.snapshot.Swap(nil)
				}
			}
		})
	}
}

// Full-length keys maximize the encoded size of the removal half of a patch.
func subscriptionRecords(collection string, first, count, chargedBytes int) []RoomRecord {
	records := make([]RoomRecord, count)
	for i := range records {
		record := RoomRecord{Collection: collection, ID: fmt.Sprintf("%048d", first+i)}
		record.Data = make([]byte, chargedBytes-record.budgetSize())
		records[i] = record
	}
	return records
}

// Read one transaction while allowing the room to advance and the sender to
// refill the queue. Check packet bounds and source identity independently of
// the order in which removals and upserts were interleaved on the wire.
func readRecordTransaction(t *testing.T, room *Room, p *peer, tick, input uint64) (upserts []*wire.StateRecord, removed []*wire.RecordKey) {
	t.Helper()
	for part := uint32(0); part <= 2*MaxVisibleRecords; part++ {
		if p.queuedReliable() == 0 {
			advanceTest(t, room, 1)
		}
		packet := recvTest(t, p)
		patch := packet.GetRecords()
		if patch == nil || patch.Epoch != room.epoch || patch.Tick != tick || patch.LastInputSequence != input ||
			patch.PartIndex != part || len(patch.Upserts)+len(patch.Removed) == 0 ||
			len(patch.Upserts)+len(patch.Removed) > recordPacketEntries || proto.Size(packet) > recordPacketBytes {
			t.Fatalf("invalid record transaction at tick %d, part %d", tick, part)
		}
		upserts = append(upserts, patch.Upserts...)
		removed = append(removed, patch.Removed...)
		if !patch.MoreParts {
			return upserts, removed
		}
	}
	t.Fatal("record transaction did not finish")
	return nil, nil
}

func TestRoomManyDisjointRecordSubscriptionsAndFullViewTurnover(t *testing.T) {
	subscriptions := make(map[ActorID]string)
	room, world := subscribedRoom(t, subscriptions)
	const count = 120
	const charge = 210
	for i := range 8 {
		group := fmt.Sprintf("%032d", i)
		subscriptions[ActorID(i+1)] = group
		world.records = append(world.records, subscriptionRecords(group, 0, count, charge)...)
	}
	var peers []*peer
	for i := range 8 {
		p, welcome := joinTest(t, room, Connection(i+1), fmt.Sprint("subscriber", i), nil)
		peers = append(peers, p)
		if !welcome.RecordBaselinePending || len(welcome.Records) != 0 {
			t.Fatal("large byte-size baseline was not deferred")
		}
		values, removed := readRecordTransaction(t, room, p, welcome.Baseline.Tick, welcome.Baseline.LastInputSequence)
		if len(values) != count || len(removed) != 0 {
			t.Fatalf("seat %d got %d records and %d removals", i, len(values), len(removed))
		}
		for _, record := range values {
			if record.Key.Collection != subscriptions[ActorID(i+1)] {
				t.Fatalf("unsubscribed baseline record %v", record.Key)
			}
		}
	}
	group := subscriptions[1]
	copy(world.records, subscriptionRecords(group, count, count, charge))
	advanceTest(t, room, 1)
	values, removed := readRecordTransaction(t, room, peers[0], uint64(room.tick), 0)
	if len(values) != count || len(removed) != count {
		t.Fatalf("turnover upserts=%d removals=%d", len(values), len(removed))
	}
	for i := range count {
		if values[i].Key.Id != fmt.Sprintf("%048d", i+count) || removed[i].Id != fmt.Sprintf("%048d", i) {
			t.Fatal("turnover left an old key or omitted a new key")
		}
	}
	for _, p := range peers[1:] {
		if p.stop.Load() || p.queuedReliable() != 0 {
			t.Fatal("unrelated subscriber was interrupted")
		}
	}
	last := world.records[len(world.records)-1]
	if _, tick, found := room.latest.RecordAt(room.tick, last.Collection, last.ID); !found || tick != room.tick {
		t.Fatal("unsubscribed records were lost from authoritative history")
	}
}

func TestRoomDenseRecordTransferBackpressureAndResume(t *testing.T) {
	const count = 3000
	subscriptions := map[ActorID]string{1: "east", 2: "other"}
	room, world := subscribedRoom(t, subscriptions)
	// The smallest valid mailbox leaves one slot for bulk data and preserves
	// the capacity promised to gameplay traffic by the room configuration.
	room.config.ReliableQueueSize = room.config.PeerInboxSize + 2
	world.records = subscriptionRecords("east", 0, count, 96)
	world.records = append(world.records, RoomRecord{Collection: "other", ID: "status"})
	first, welcome := joinTest(t, room, 1, "first", nil)
	tick := welcome.Baseline.Tick
	if !welcome.RecordBaselinePending || len(welcome.Records) != 0 {
		t.Fatal("expected a deferred dense baseline")
	}
	other, small := joinTest(t, room, 2, "other", nil)
	if small.RecordBaselinePending || len(small.Records) != 1 {
		t.Fatal("small view lost the inline handshake")
	}
	world.records[count].Data = []byte("working")
	world.records[0].Data = []byte("updated during transfer")
	enqueue(t, room, first, "", &wire.Packet{Body: &wire.Packet_Inputs{Inputs: &wire.InputBatch{
		Epoch: room.epoch, FirstSequence: 1, Samples: []*wire.InputSample{{ClientTick: tick}},
	}}})
	advanceTest(t, room, 5)
	if first.gone.Load() || first.stop.Load() || first.queuedReliable() != 1 || first.snapshot.Load() == nil {
		t.Fatal("a stalled baseline overflowed the peer or interrupted actor snapshots")
	}
	var snapshot wire.Packet
	if err := proto.Unmarshal(first.snapshot.Load().data, &snapshot); err != nil || snapshot.GetSnapshot().GetLastInputSequence() != 1 {
		t.Fatal("actor stream lost its consumed input during a stalled record baseline")
	}
	if patch := recvTest(t, other).GetRecords(); len(patch.GetUpserts()) != 1 || string(patch.Upserts[0].Data) != "working" {
		t.Fatal("stalled subscriber blocked an independent update")
	}
	// The baseline must retain its initial tick, input watermark and payload
	// while newer simulation frames and inputs continue to be consumed.
	values, removed := readRecordTransaction(t, room, first, tick, 0)
	if len(values) != count || len(removed) != 0 || string(values[0].Data) == "updated during transfer" {
		t.Fatal("dense baseline was incomplete or mixed different frames")
	}
	advanceTest(t, room, 1)
	values, removed = readRecordTransaction(t, room, first, uint64(room.tick), 1)
	if len(values) != 1 || len(removed) != 0 || string(values[0].Data) != "updated during transfer" {
		t.Fatal("latest update was lost behind the baseline")
	}
	world.records = append(world.records, subscriptionRecords("west", count, count, 96)...)
	subscriptions[1] = "west"
	advanceTest(t, room, 1)
	interrupted := recvTest(t, first).GetRecords()
	if interrupted == nil || !interrupted.MoreParts || interrupted.PartIndex != 0 {
		t.Fatal("expected a multipart area transition")
	}
	enqueue(t, room, first, "", &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: room.epoch, Sequence: 1, Kind: 0,
	}}})
	advanceTest(t, room, 1)
	if result := recvTest(t, first).GetResult(); result.GetSequence() != 1 || result.GetCode() != wire.ResultCode_RESULT_CODE_REJECTED {
		t.Fatal("area transfer blocked the action receipt")
	}
	resume, restored := joinTest(t, room, 3, "", welcome.ResumeToken)
	if restored.ActorId != welcome.ActorId || !restored.RecordBaselinePending || !first.gone.Load() {
		t.Fatal("reconnect did not take ownership of the original seat")
	}
	values, removed = readRecordTransaction(t, room, resume, restored.Baseline.Tick, restored.Baseline.LastInputSequence)
	if len(values) != count || len(removed) != 0 {
		t.Fatal("resumed seat did not get a self-contained baseline")
	}
	for i, value := range values {
		if value.Key.Collection != "west" || value.Key.Id != fmt.Sprintf("%048d", count+i) {
			t.Fatal("resumed baseline contains stale or missing area records")
		}
	}
}

func TestRoomRecordCountAndByteLimits(t *testing.T) {
	group := strings.Repeat("a", 32)
	for _, tc := range []struct{ count, charge int }{
		{MaxRoomRecords, 96},
		{MaxRoomRecordBytes / 1024, 1024},
	} {
		records := subscriptionRecords(group, 0, tc.count, tc.charge)
		if _, err := normalizeRecords(records); err != nil {
			t.Fatalf("at limit: %v", err)
		}
		records = append(records, RoomRecord{Collection: group, ID: "extra"})
		if _, err := normalizeRecords(records); err == nil {
			t.Fatal("accepted a world above its record limits")
		}
	}
}

type mixedRecordWorld struct{ *subscriptionTestWorld }

func (*mixedRecordWorld) RecordGrid() RecordGrid { return RecordGrid{CellSize: 100} }

func (w *mixedRecordWorld) InitialFrame() (Frame, error) {
	frame, err := w.testWorld.InitialFrame()
	frame.RegionChanges = []RegionChange{{Record: RoomRecord{Collection: "local", ID: "one"}}}
	return frame, err
}

func TestCombinedVisibleCapacityFailureIsSeatLocal(t *testing.T) {
	world := &mixedRecordWorld{&subscriptionTestWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)}}}
	room, err := newRoom("combined", RoomOptions{Config: DefaultRoomConfig(), NewWorld: func([]byte) (World, error) { return world, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.finish(nil) })
	world.records = subscriptionRecords("global", 0, MaxVisibleRecords, 96)
	for i := range world.records {
		world.records[i].Owner = 1
	}
	p := newPeer(1, room.config.ReliableQueueSize)
	enqueue(t, room, p, "too-dense", &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{Version: ProtocolVersion, Room: room.name}}})
	advanceTest(t, room, 1)
	if code := recvTest(t, p).GetFailure().GetCode(); code != wire.FailureCode_FAILURE_CODE_RECORD_VIEW_LIMIT || !p.stop.Load() {
		t.Fatalf("oversized combined view returned %s", code)
	}
	other, welcome := joinTest(t, room, 2, "healthy", nil)
	if other.stop.Load() || len(welcome.Records) != 1 || welcome.Records[0].Key.Collection != "local" {
		t.Fatal("the oversized receiver interrupted another seat")
	}
}
