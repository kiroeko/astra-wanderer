package netcode

import (
	"bytes"
	"errors"
	"slices"
	"testing"
)

type eventTestWorld struct {
	*testWorld
	initial []WorldEvent
	events  map[Tick][]WorldEvent
}

func (w *eventTestWorld) InitialFrame() (Frame, error) {
	frame, err := w.testWorld.InitialFrame()
	frame.Events = w.initial
	return frame, err
}

func (w *eventTestWorld) Step(input TickInput, history History) (Frame, error) {
	frame, err := w.testWorld.Step(input, history)
	frame.Events = w.events[input.Tick]
	for i := range frame.Actors {
		actor := &frame.Actors[i]
		actor.Space = 1
		actor.X, actor.Z = -11, -11
		switch actor.ID {
		case 1:
			if input.Tick == 6 {
				actor.Space = 2
			}
		case 2:
			actor.X = 20
		case 3:
			if input.Tick < 5 {
				actor.Space = 2
			}
		}
	}
	return frame, err
}

type regionalEventTestWorld struct{ *eventTestWorld }

func (*regionalEventTestWorld) RecordGrid() RecordGrid { return RecordGrid{CellSize: 10, Radius: 1} }

func TestRegionalEventsShareRecordAOIAndActorPolicy(t *testing.T) {
	near := &EventPosition{Space: 1, X: -1, Z: -1}
	for _, tc := range []struct {
		name          string
		ownActorsOnly bool
	}{{"all-actors", false}, {"own-actor", true}} {
		t.Run(tc.name, func(t *testing.T) {
			world := &regionalEventTestWorld{&eventTestWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)}, events: map[Tick][]WorldEvent{
				4: {{Kind: 1}, {Kind: 2, Area: near}, {Kind: 3, Area: &EventPosition{Space: 1, X: 20, Z: -11}},
					{Kind: 4, Area: &EventPosition{Space: 2, X: -1, Z: -1}},
					{Kind: 5, Area: near, Source: 2}, {Kind: 6, Area: near, Target: 2}},
				6: {{Kind: 7, Area: near}},
			}}}
			options := RoomOptions{Config: DefaultRoomConfig(), NewWorld: func([]byte) (World, error) { return world, nil }}
			if tc.ownActorsOnly {
				options.VisibleActor = func(ActorState, ActorState) bool { return false }
			}
			room, err := newRoom("regional-events", options)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { room.finish(nil) })
			first, welcome := joinTest(t, room, 1, "one", nil)
			second, _ := joinTest(t, room, 2, "two", nil)
			third, _ := joinTest(t, room, 3, "three", nil)
			check := func(p *peer, tick uint64, want ...uint32) {
				t.Helper()
				if len(want) == 0 {
					if p.queuedReliable() != 0 {
						t.Fatalf("seat %d received stale or out-of-area event", p.id)
					}
					return
				}
				batch := recvTest(t, p).GetEvents()
				var got []uint32
				for _, e := range batch.GetItems() {
					got = append(got, e.Kind)
				}
				if batch.GetTick() != tick || !slices.Equal(got, want) || p.queuedReliable() != 0 {
					t.Fatalf("seat %d tick %d: got %v want %v", p.id, tick, got, want)
				}
			}
			advanceTest(t, room, 1)
			if tc.ownActorsOnly {
				check(first, 4, 1, 2)
			} else {
				check(first, 4, 1, 2, 5, 6)
			}
			check(second, 4, 1, 3)
			check(third, 4, 1, 4)
			advanceTest(t, room, 1) // Third seat enters the area after the effect.
			check(third, 5)
			advanceTest(t, room, 1) // First seat leaves the floor on this tick.
			check(first, 6)
			check(second, 6)
			check(third, 6, 7)
			first.gone.Store(true)
			advanceTest(t, room, 1)
			resumed, fresh := joinTest(t, room, 4, "", welcome.ResumeToken)
			if fresh.ActorId != welcome.ActorId {
				t.Fatal("resume lost seat")
			}
			check(resumed, 8) // The previous effect is transient across reconnects.
		})
	}
}

func TestPositionedEventsRequireGridBeforeInitialAndStepCommit(t *testing.T) {
	event := WorldEvent{Kind: 8, Area: &EventPosition{}}
	for _, tc := range []struct {
		name    string
		initial bool
	}{{"initial", true}, {"step", false}} {
		t.Run(tc.name, func(t *testing.T) {
			world := &eventTestWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)}, events: map[Tick][]WorldEvent{1: {event}}}
			if tc.initial {
				world.initial = []WorldEvent{event}
			}
			var journal bytes.Buffer
			room, err := newRoom("invalid-area", RoomOptions{Config: DefaultRoomConfig(), Ruleset: "test/v1", Record: &journal, NewWorld: func([]byte) (World, error) { return world, nil },
				ObserveEvents: func(RoomEvents) error { t.Fatal("invalid event reached observer"); return nil }})
			if tc.initial {
				if err == nil || journal.Len() != 0 {
					t.Fatal("invalid initial event committed")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			size := journal.Len()
			if err := room.advance(t.Context()); err == nil || room.tick != 0 || journal.Len() != size {
				t.Fatal("invalid stepped event committed")
			}
			room.finish(nil)
		})
	}
}

func TestServerEventDetailsAreFrozenAndVerifiedDuringReplay(t *testing.T) {
	position := &EventPosition{Space: 3, X: -7, Z: 12}
	event := WorldEvent{Kind: 1, Area: position, ServerData: []byte{71}}
	frame, err := normalizeFrame(Frame{Events: []WorldEvent{event}}, TickInput{Tick: 1}, DefaultRoomConfig())
	if err != nil {
		t.Fatal(err)
	}
	digest := frameDigest(frame)
	position.X++
	event.ServerData[0]++
	if frame.Events[0].Area.X != -7 || frame.Events[0].ServerData[0] != 71 || frameDigest(frame) != digest {
		t.Fatal("normalized event retained mutable world data")
	}
	factory := func([]byte) (World, error) {
		return &regionalEventTestWorld{&eventTestWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)}, events: map[Tick][]WorldEvent{1: {event}}}}, nil
	}
	var journal bytes.Buffer
	room, err := newRoom("area-replay", RoomOptions{Config: DefaultRoomConfig(), NewWorld: factory, Ruleset: "test/v1", Record: &journal})
	if err != nil {
		t.Fatal(err)
	}
	advanceTest(t, room, 1)
	room.finish(nil)
	rules := ReplayRulesets{"test/v1": factory}
	if _, err := rules.Verify(bytes.NewReader(journal.Bytes()), nil, false); err != nil {
		t.Fatal(err)
	}
	position.Space++
	var divergence *ReplayDivergence
	if _, err := rules.Verify(bytes.NewReader(journal.Bytes()), nil, false); !errors.As(err, &divergence) || divergence.Tick != 1 {
		t.Fatalf("position drift escaped replay: %v", err)
	}
	position.Space--
	event.ServerData[0]++
	if _, err := rules.Verify(bytes.NewReader(journal.Bytes()), nil, false); !errors.As(err, &divergence) || divergence.Tick != 1 {
		t.Fatalf("server data drift escaped replay: %v", err)
	}
}
