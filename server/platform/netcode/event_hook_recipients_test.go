package netcode

import (
	"bytes"
	"context"
	"slices"
	"testing"
)

func TestTargetedEventsAreIsolatedFromHostHooks(t *testing.T) {
	world := &recordEventWorld{
		testWorld: &testWorld{players: make(map[ActorID]ActorState)},
		positions: map[ActorID]int32{1: 1, 2: 1},
	}
	private := WorldEvent{Kind: 5, Payload: []byte{0, 255}, ServerData: []byte{7},
		Area: &EventPosition{X: 1}, Recipients: &EventRecipients{Only: []ActorID{2}, Except: []ActorID{1}}}
	checkAndChange := func(batch RoomEvents) {
		t.Helper()
		if len(batch.Events) != 1 || len(batch.Members) != 2 {
			t.Fatalf("unexpected host hook batch: %+v", batch)
		}
		event := &batch.Events[0]
		if event.Recipients == nil || !slices.Equal(event.Recipients.Only, []ActorID{2}) ||
			!slices.Equal(event.Recipients.Except, []ActorID{1}) || event.Area.X != 1 ||
			!bytes.Equal(event.Payload, private.Payload) || !bytes.Equal(event.ServerData, private.ServerData) {
			t.Fatalf("a host hook observed modified event data: %+v", event)
		}
		event.Recipients.Only[0] = 1
		event.Recipients.Except[0] = 2
		event.Area.X = 100
		event.Payload[0] = 6
		event.ServerData[0] = 0
		event.Recipients = nil
		batch.Members[0].Actor = 999
	}
	room, err := newRoom("hook-isolation", RoomOptions{
		Config:   DefaultRoomConfig(),
		NewWorld: func([]byte) (World, error) { return world, nil },
		CommitEvents: func(_ context.Context, batch RoomEvents) error {
			checkAndChange(batch)
			return nil
		},
		ObserveEvents: func(batch RoomEvents) error {
			checkAndChange(batch)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.finish(nil) })
	alice, _ := joinTest(t, room, 81, "alice", nil)
	bob, _ := joinTest(t, room, 82, "bob", nil)
	world.events = []WorldEvent{private}
	advanceTest(t, room, 1)
	expectDirectedEvents(t, alice, uint64(room.tick), 0, world.events)
	expectDirectedEvents(t, bob, uint64(room.tick), 0, world.events, 0)
}
