package netcode

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/wire"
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

func subscribedRoom(t *testing.T, subscriptions map[ActorID]string) (*Room, *subscriptionTestWorld) {
	t.Helper()
	world := &subscriptionTestWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)}}
	room, err := newRoom("subscriptions", RoomOptions{
		Config:   DefaultRoomConfig(),
		NewWorld: func([]byte) (World, error) { return world, nil },
		VisibleRecord: func(receiver ActorState, record RoomRecord) bool {
			return subscriptions[receiver.ID] == record.Collection
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.finish(nil) })
	return room, world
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

func TestRoomManyDisjointRecordSubscriptionsAndFullViewTurnover(t *testing.T) {
	subscriptions := make(map[ActorID]string)
	room, world := subscribedRoom(t, subscriptions)
	const perRecord = MaxVisibleRecordBytes / MaxVisibleRecords
	for i := range 8 {
		group := fmt.Sprintf("%032d", i)
		subscriptions[ActorID(i+1)] = group
		world.records = append(world.records, subscriptionRecords(group, 0, MaxVisibleRecords, perRecord)...)
	}
	var peers []*peer
	for i := range 8 {
		p, welcome := joinTest(t, room, Connection(i+1), fmt.Sprint("subscriber", i), nil)
		peers = append(peers, p)
		if len(welcome.Records) != MaxVisibleRecords {
			t.Fatalf("seat %d received %d baseline records", i, len(welcome.Records))
		}
		for _, record := range welcome.Records {
			if record.Key.Collection != subscriptions[ActorID(i+1)] {
				t.Fatalf("unsubscribed baseline record %v", record.Key)
			}
		}
	}
	group := subscriptions[1]
	copy(world.records, subscriptionRecords(group, MaxVisibleRecords, MaxVisibleRecords, perRecord))
	advanceTest(t, room, 1)
	packet := recvTest(t, peers[0])
	patch := packet.GetRecords()
	if len(patch.GetUpserts()) != MaxVisibleRecords || len(patch.GetRemoved()) != MaxVisibleRecords {
		t.Fatalf("turnover upserts=%d removals=%d", len(patch.GetUpserts()), len(patch.GetRemoved()))
	}
	for i := range MaxVisibleRecords {
		if patch.Upserts[i].Key.Id != fmt.Sprintf("%048d", i+MaxVisibleRecords) || patch.Removed[i].Id != fmt.Sprintf("%048d", i) {
			t.Fatal("turnover left an old key or omitted a new key")
		}
	}
	if size := proto.Size(packet); size <= MaxVisibleRecordBytes || size > MaxPacketBytes {
		t.Fatalf("encoded full-turnover packet is %d bytes", size)
	}
	for _, p := range peers[1:] {
		if p.stop.Load() || len(p.reliable) != 0 {
			t.Fatal("unrelated subscriber was interrupted")
		}
	}
	last := world.records[len(world.records)-1]
	if _, tick, found := room.latest.RecordAt(room.tick, last.Collection, last.ID); !found || tick != room.tick {
		t.Fatal("unsubscribed records were lost from authoritative history")
	}
}

func TestRoomRecordViewOverflowIsolatedAndResumable(t *testing.T) {
	for _, overflow := range []string{"count", "bytes"} {
		t.Run(overflow, func(t *testing.T) {
			a, b := strings.Repeat("a", 32), strings.Repeat("b", 32)
			room, world := subscribedRoom(t, map[ActorID]string{1: a, 2: b, 3: a, 4: a})
			const perRecord = MaxVisibleRecordBytes / MaxVisibleRecords
			private := subscriptionRecords(a, 0, MaxVisibleRecords, perRecord)
			shared := RoomRecord{Collection: b, ID: "status"}
			world.records = append(world.records, private...)
			world.records = append(world.records, shared)
			first, original := joinTest(t, room, 1, "first", nil)
			other, _ := joinTest(t, room, 2, "other", nil)
			world.records[MaxVisibleRecords].Data = []byte("working")
			switch overflow {
			case "count":
				// Stay within the byte budget to exercise the count independently.
				world.records[0].Data = nil
				world.records = append(world.records, RoomRecord{Collection: a, ID: "extra"})
			case "bytes":
				world.records[0].Data = append(bytes.Clone(private[0].Data), 0)
			}
			pending := newPeer(3, room.config.ReliableQueueSize)
			enqueue(t, room, pending, "late", &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
				Version: ProtocolVersion, Room: room.name,
			}}})
			advanceTest(t, room, 1)
			for _, p := range []*peer{first, pending} {
				if code := recvTest(t, p).GetFailure().GetCode(); code != wire.FailureCode_FAILURE_CODE_RECORD_VIEW_LIMIT || !p.stop.Load() || len(p.reliable) != 0 {
					t.Fatalf("receiver %d did not get exactly one overflow failure: %s", p.id, code)
				}
			}
			patch := recvTest(t, other).GetRecords()
			if len(patch.GetUpserts()) != 1 || string(patch.Upserts[0].Data) != "working" || other.stop.Load() {
				t.Fatal("healthy subscriber lost its update")
			}
			world.records = []RoomRecord{private[1], private[2], shared}
			_, resumed := joinTest(t, room, 4, "", original.ResumeToken)
			if resumed.ActorId != original.ActorId || len(resumed.Records) != 2 || resumed.Records[0].Key.Id != private[1].ID {
				t.Fatal("resumed receiver did not rebuild the exact current baseline")
			}
			_, fresh := joinTest(t, room, 5, "late", nil)
			if fresh.ActorId == 3 || len(fresh.Records) != 2 {
				t.Fatal("failed first baseline held an unusable seat")
			}
		})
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
