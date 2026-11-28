package netcode

import (
	"bytes"
	"math"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

func TestActorDataAndStatusesAreOwnedByTheFrameAndRecoverable(t *testing.T) {
	payload := []byte{4, 5}
	statuses := []ActorStatus{{ID: 9, ExpiresAtTick: 120}, {ID: 3}}
	input := Frame{Actors: []ActorState{{ID: 1, Data: payload, Statuses: statuses}}}
	frame, err := normalizeFrame(input, TickInput{Tick: 1}, DefaultRoomConfig())
	if err != nil {
		t.Fatal(err)
	}
	history := newHistory(2, Frame{})
	history.append(1, frame)
	checkpoint := &ActorCheckpoint{}
	checkpoint.state.Store(&frame.Actors[0])
	payload[0] = 1
	statuses[0].ID = 88
	copyAt, _, _ := history.ActorAt(1, 1)
	copyAt.Data[1] = 2
	copyAt.Statuses[0].ID = 33
	_, states := history.state()
	states[0].Data[1] = 3
	states[0].Statuses[1].ID = 44
	saved, _ := checkpoint.Latest()
	saved.Data[0] = 6
	saved.Statuses[1].ExpiresAtTick = 7
	wireActor := encodeActors(frame.Actors)[0]
	if !bytes.Equal(wireActor.Data, []byte{4, 5}) {
		t.Fatalf("game payload changed after publication: %v", wireActor.Data)
	}
	if got := wireActor.GetStatuses(); len(got) != 2 || got[0].Id != 3 || got[0].ExpiresAtTick != 0 || got[1].Id != 9 || got[1].ExpiresAtTick != 120 {
		t.Fatalf("status order, expiry or immutable frame lost: %v", got)
	}
}

type statusBudgetWorld struct {
	*testWorld
	statuses []ActorStatus
	records  []RoomRecord
}

func (w *statusBudgetWorld) Step(input TickInput, history History) (Frame, error) {
	frame, err := w.testWorld.Step(input, history)
	frame.Actors[0].Statuses, frame.Records = w.statuses, w.records
	return frame, err
}

func TestLargeActorStatusBaselineDefersRecordsAndRejectsOversize(t *testing.T) {
	w := &statusBudgetWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)}}
	for i := range 3400 {
		w.statuses = append(w.statuses, ActorStatus{ID: uint32(i + 1), ExpiresAtTick: math.MaxUint64})
	}
	for i := range 19 {
		w.records = append(w.records, RoomRecord{Collection: "shared", ID: string(rune('a' + i)), Data: make([]byte, 1000)})
	}
	room, err := newRoom("budget", RoomOptions{Config: DefaultRoomConfig(), NewWorld: func([]byte) (World, error) { return w, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.finish(nil) })
	p, welcome := joinTest(t, room, 1, "observer", nil)
	baseline := welcome.Baseline.Actors[len(welcome.Baseline.Actors)-1]
	if !welcome.RecordBaselinePending || len(welcome.Records) != 0 || len(baseline.Statuses) != len(w.statuses) ||
		proto.Size(&wire.Packet{Body: &wire.Packet_Welcome{Welcome: welcome}}) > MaxPacketBytes {
		t.Fatal("large actor baseline was truncated or left no room for record paging")
	}
	if patch := recvTest(t, p).GetRecords(); len(patch.GetUpserts()) != len(w.records) {
		t.Fatalf("deferred record baseline lost: %v", patch)
	}
	if p.snapshot.Load() != nil {
		t.Fatal("the join tick should publish only a reliable actor baseline")
	}
	advanceTest(t, room, int(room.config.SnapshotIntervalTicks)-1)
	batch := p.snapshot.Load()
	if batch == nil || len(batch.parts) < 2 {
		t.Fatal("the same large actor view should fragment after joining")
	}
	var snapshot wire.Packet
	if err := proto.Unmarshal(joinSnapshotParts(t, batch.parts), &snapshot); err != nil {
		t.Fatal(err)
	}
	actors := snapshot.GetSnapshot().GetActors()
	if len(actors) != len(welcome.Baseline.Actors) || actors[len(actors)-1].Id != baseline.Id ||
		len(actors[len(actors)-1].Statuses) != len(baseline.Statuses) || snapshot.GetSnapshot().Tick != uint64(room.tick) {
		t.Fatal("fragmented actor view lost actors, statuses or the source tick")
	}
	for _, invalid := range [][]ActorStatus{
		{{ID: 0}}, {{ID: 3}, {ID: 3}}, {{ID: 3, ExpiresAtTick: 1}}, make([]ActorStatus, MaxPacketBytes),
	} {
		if _, err := normalizeFrame(Frame{Actors: []ActorState{{ID: 1, Statuses: invalid}}}, TickInput{Tick: 1}, room.config); err == nil {
			t.Fatal("accepted invalid or oversized fast state")
		}
	}
	if _, err := normalizeFrame(Frame{Actors: []ActorState{{ID: 1, Data: make([]byte, MaxPacketBytes)}}}, TickInput{Tick: 1}, room.config); err == nil {
		t.Fatal("accepted a game payload larger than the snapshot budget")
	}
}
