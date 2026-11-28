package netcode

import (
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

type visibilityWorld struct{ *testWorld }

func (w visibilityWorld) Step(input TickInput, history History) (Frame, error) {
	frame, err := w.testWorld.Step(input, history)
	for i := range frame.Actors {
		switch frame.Actors[i].ID {
		case 2:
			frame.Actors[i].Space = 2
		case targetID:
			if input.Tick == 3 {
				frame.Actors[i].Space = 2
			}
		}
	}
	if input.Tick == 3 {
		frame.Events = append(frame.Events, WorldEvent{Kind: 101, Source: targetID}, WorldEvent{Kind: 102})
	}
	return frame, err
}

func TestRoomProjectsBaselinesSnapshotsAndEvents(t *testing.T) {
	config := DefaultRoomConfig()
	config.SnapshotIntervalTicks = 1
	room, err := newRoom("view", RoomOptions{
		Config: config, NewWorld: func([]byte) (World, error) {
			return visibilityWorld{&testWorld{players: make(map[ActorID]ActorState)}}, nil
		},
		VisibleActor: func(receiver, other ActorState) bool { return receiver.Space == other.Space },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer room.world.Close()
	assertActors := func(snapshot *wire.Snapshot, want ...uint32) {
		t.Helper()
		ids := make([]uint32, 0, len(snapshot.GetActors()))
		for _, actor := range snapshot.GetActors() {
			ids = append(ids, actor.Id)
		}
		if !slices.Equal(ids, want) {
			t.Fatalf("visible actors at tick %d = %v, want %v", snapshot.GetTick(), ids, want)
		}
	}
	snapshot := func(p *peer) *wire.Snapshot {
		t.Helper()
		datagram := p.snapshot.Load()
		if datagram == nil {
			t.Fatal("missing snapshot")
		}
		var packet wire.Packet
		if err := proto.Unmarshal(datagram.data, &packet); err != nil {
			t.Fatal(err)
		}
		return packet.GetSnapshot()
	}
	first, firstWelcome := joinTest(t, room, 1, "first", nil)
	assertActors(firstWelcome.Baseline, 1, uint32(targetID))
	second, secondWelcome := joinTest(t, room, 2, "second", nil)
	assertActors(secondWelcome.Baseline, 2)
	advanceTest(t, room, 1)
	assertActors(snapshot(first), 1)
	assertActors(snapshot(second), 2, uint32(targetID))
	if events := recvTest(t, first).GetEvents().GetItems(); len(events) != 1 || events[0].Kind != 102 {
		t.Fatalf("events for first = %+v", events)
	}
	if events := recvTest(t, second).GetEvents().GetItems(); len(events) != 2 || events[0].Source != uint32(targetID) {
		t.Fatalf("events for second = %+v", events)
	}
	if state, tick, found := room.HistoricalActor(3, targetID); !found || tick != 3 || state.Space != 2 {
		t.Fatalf("full history lost hidden actor: %v %v %v", state, tick, found)
	}
	advanceTest(t, room, 1)
	assertActors(snapshot(first), 1, uint32(targetID))
	assertActors(snapshot(second), 2)
}
