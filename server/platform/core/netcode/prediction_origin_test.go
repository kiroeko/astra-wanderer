package netcode

import (
	"bytes"
	"errors"
	"math"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

func TestPredictionOriginsAreScopedAndOwnedByFrame(t *testing.T) {
	action := (Command{Actor: 1, Sequence: 8}).PredictionOrigin(0)
	step := (StepInput{Actor: 1, Sequence: 8}).PredictionOrigin(0)
	other := (Command{Actor: 2, Sequence: 8}).PredictionOrigin(0)
	sibling := (Command{Actor: 1, Sequence: 8}).PredictionOrigin(1)
	frame, err := normalizeFrame(Frame{
		Actors: []ActorState{{ID: 10, Origin: action}, {ID: 11, Origin: step}, {ID: 12, Origin: other}, {ID: 13, Origin: sibling}},
		Events: []WorldEvent{{Kind: 1, Origin: action}, {Kind: 1, Origin: step}},
	}, TickInput{Tick: 1}, DefaultRoomConfig())
	if err != nil {
		t.Fatal(err)
	}
	want := []PredictionOrigin{{1, PredictionAction, 8, 0}, {1, PredictionStep, 8, 0}, {2, PredictionAction, 8, 0}, {1, PredictionAction, 8, 1}}
	for i, expected := range want {
		if got := frame.Actors[i].Origin; got == nil || *got != expected {
			t.Fatalf("normalized actor %d origin = %v, want %+v", i, got, expected)
		}
	}
	wireActors := encodeActors(frame.Actors)
	if got := wireActors[1].GetPredictionOrigin(); got.GetActorId() != 1 || got.GetStream() != wire.InputOriginStream_INPUT_ORIGIN_STREAM_STEP || got.GetSequence() != 8 || got.GetOrdinal() != 0 {
		t.Fatalf("projected actor origin = %v", got)
	}

	digest := frameDigest(frame)
	action.Sequence = 97
	step.Ordinal = 4
	history := newHistory(0, frame)
	read, _, found := history.ActorAt(0, 11)
	if !found || read.Origin == nil {
		t.Fatal("actor history lost its prediction origin")
	}
	read.Origin.Ordinal = 92
	if frameDigest(frame) != digest {
		t.Fatal("a world or history consumer mutated an accepted prediction origin")
	}
}

func TestPredictionOriginsRejectInvalidFrameOutput(t *testing.T) {
	good := (Command{Actor: 1, Sequence: 1}).PredictionOrigin(0)
	for _, tc := range []struct {
		name  string
		frame Frame
	}{
		{"zero actor", Frame{Actors: []ActorState{{ID: 2, Origin: &PredictionOrigin{Stream: PredictionAction, Sequence: 1}}}}},
		{"zero sequence", Frame{Events: []WorldEvent{{Kind: 1, Origin: &PredictionOrigin{Actor: 1, Stream: PredictionStep}}}}},
		{"unknown stream", Frame{Actors: []ActorState{{ID: 2, Origin: &PredictionOrigin{Actor: 1, Stream: 3, Sequence: 1}}}}},
		{"duplicate actor origin", Frame{Actors: []ActorState{{ID: 2, Origin: good}, {ID: 3, Origin: good}}}},
		{"duplicate event origin across delivery lanes", Frame{Events: []WorldEvent{{Kind: 1, Origin: good}, {Kind: 2, Origin: good, AfterRecords: true}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := normalizeFrame(tc.frame, TickInput{Tick: 1}, DefaultRoomConfig()); err == nil {
				t.Fatal("invalid prediction origin was accepted")
			}
		})
	}
	remainingBytes := MaxPacketBytes - maxStateContractsBytes - 512 - 80
	actor := ActorState{ID: 1, Data: make([]byte, remainingBytes-1-protowire.SizeVarint(uint64(remainingBytes)))}
	if _, err := normalizeFrame(Frame{Actors: []ActorState{actor}}, TickInput{}, DefaultRoomConfig()); err != nil {
		t.Fatalf("unadorned actor is already over budget: %v", err)
	}
	actor.Origin = (Command{Actor: math.MaxUint32, Sequence: math.MaxUint64}).PredictionOrigin(math.MaxUint32)
	if _, err := normalizeFrame(Frame{Actors: []ActorState{actor}}, TickInput{}, DefaultRoomConfig()); err == nil {
		t.Fatal("actor origin did not consume its part of the packet budget")
	}
}

func TestPredictionOriginsSurviveEventDeliveryAndHookIsolation(t *testing.T) {
	world := &recordEventWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)}, positions: map[ActorID]int32{1: 1, 2: 20}}
	checkAndChange := func(batch RoomEvents) {
		t.Helper()
		for i, event := range batch.Events {
			if event.Origin == nil || event.Origin.Sequence != 3 || event.Origin.Ordinal != uint32(i) {
				t.Fatalf("a trusted hook observed the wrong origin: %+v", event.Origin)
			}
			event.Origin.Sequence = 99
		}
	}
	room, err := newRoom("prediction-origin", RoomOptions{Config: DefaultRoomConfig(), NewWorld: func([]byte) (World, error) { return world, nil },
		ObserveEvents: func(batch RoomEvents) error { checkAndChange(batch); return nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.finish(nil) })
	near, _ := joinTest(t, room, 1, "near", nil)
	far, _ := joinTest(t, room, 2, "far", nil)
	cmd := Command{Actor: 1, Sequence: 3}
	world.events = []WorldEvent{
		{Kind: 1, Source: 1, Origin: cmd.PredictionOrigin(0)},
		{Kind: 2, Source: 1, Origin: cmd.PredictionOrigin(1), AfterRecords: true},
		{Kind: 3, Source: 1, Origin: cmd.PredictionOrigin(2), Unreliable: true},
	}
	advanceTest(t, room, 1)
	if len(far.reliable) != 0 || len(far.pages) != 0 || far.unreliableEvents.Load() != nil {
		t.Fatal("prediction metadata changed event AOI filtering")
	}
	immediate := recvTest(t, near).GetEvents()
	gated := recvTest(t, near).GetEvents()
	var datagram wire.Packet
	slot := near.unreliableEvents.Load()
	if slot == nil {
		t.Fatal("missing projected unreliable event")
	}
	if err := proto.Unmarshal(slot.data, &datagram); err != nil {
		t.Fatal(err)
	}
	for i, batch := range []*wire.Events{immediate, gated, datagram.GetEvents()} {
		if batch == nil || len(batch.Items) != 1 || batch.Items[0].Index != uint32(i) {
			t.Fatalf("event lane %d lost its identity: %v", i, batch)
		}
		origin := batch.Items[0].GetPredictionOrigin()
		if origin.GetActorId() != 1 || origin.GetStream() != wire.InputOriginStream_INPUT_ORIGIN_STREAM_ACTION || origin.GetSequence() != 3 || origin.GetOrdinal() != uint32(i) {
			t.Fatalf("event lane %d lost its origin: %v", i, origin)
		}
	}
}

func TestReplayDetectsChangedPredictionOrigin(t *testing.T) {
	origin := (StepInput{Actor: 1, Sequence: 7}).PredictionOrigin(2)
	factory := func([]byte) (World, error) {
		return &eventTestWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)},
			events: map[Tick][]WorldEvent{1: {{Kind: 1, Origin: origin}}}}, nil
	}
	var journal bytes.Buffer
	room, err := newRoom("prediction-replay", RoomOptions{Config: DefaultRoomConfig(), NewWorld: factory, Ruleset: "test/v1", Record: &journal})
	if err != nil {
		t.Fatal(err)
	}
	advanceTest(t, room, 1)
	room.finish(nil)
	if tick, err := Replay(bytes.NewReader(journal.Bytes()), factory, nil); err != nil || tick != 1 {
		t.Fatalf("prediction origin failed to verify through tick %d: %v", tick, err)
	}
	origin.Ordinal++
	var divergence *ReplayDivergence
	if _, err := Replay(bytes.NewReader(journal.Bytes()), factory, nil); !errors.As(err, &divergence) || divergence.Tick != 1 {
		t.Fatalf("changed prediction provenance did not cause divergence: %v", err)
	}
}
