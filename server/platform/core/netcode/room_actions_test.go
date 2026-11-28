package netcode

import (
	"bytes"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

type actionResponseWorld struct {
	*testWorld
	calls int
}

func makeActionResponseWorld([]byte) (World, error) {
	return &actionResponseWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)}}, nil
}

func (w *actionResponseWorld) Step(input TickInput, history History) (Frame, error) {
	frame, err := w.testWorld.Step(input, history)
	if err != nil || len(input.Commands) == 0 {
		return frame, err
	}
	frame.CommandResponses = make([][]byte, len(input.Commands))
	for i, command := range input.Commands {
		if len(command.Payload) != 1 {
			continue
		}
		w.calls++
		frame.CommandApplied[i] = command.Payload[0] != 0
		frame.CommandResponses[i] = []byte{byte(w.calls), command.Payload[0]}
	}
	return frame, nil
}

func TestRegisteredRoomActionRepliesArePrivateReplayableAndDeduplicated(t *testing.T) {
	var journal bytes.Buffer
	validationCalls := 0
	actions := []ActionRegistration{{Kind: 7, Name: "fixture", PayloadBytes: []int{1}, Validate: func(caller RoomMember, payload []byte) bool {
		validationCalls++
		return caller.Principal == "allowed" && payload[0] < 10
	}}}
	room, err := newRoom("responses", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeActionResponseWorld,
		Actions: actions, Record: &journal, Ruleset: "actions/v1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if !room.Closed() {
			room.finish(nil)
		}
	})
	actions[0].Kind = 1
	actions[0].PayloadBytes[0] = 3
	catalog := room.ActionCatalog()
	if !catalog.Restricted || len(catalog.Actions) != 1 || catalog.Actions[0].Kind != 7 ||
		catalog.Actions[0].Name != "fixture" || len(catalog.Actions[0].PayloadBytes) != 1 ||
		catalog.Actions[0].PayloadBytes[0] != 1 || validationCalls != 0 {
		t.Fatalf("catalog diverged from the admitted registration or evaluated its validator: %+v", catalog)
	}
	catalog.Actions[0].PayloadBytes[0] = 2
	caller, welcome := joinTest(t, room, 1, "allowed", nil)
	other, _ := joinTest(t, room, 2, "unauthorized", nil)

	send := func(peer *peer, sequence uint64, kind uint32, payload []byte) {
		enqueue(t, room, peer, "", &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
			Epoch: room.epoch, Sequence: sequence, Kind: kind, IssuedTick: uint64(room.tick + 1), Payload: payload,
		}}})
	}
	expect := func(peer *peer, sequence uint64, code wire.ResultCode, payload []byte) uint64 {
		t.Helper()
		result := recvTest(t, peer).GetResult()
		if result.GetSequence() != sequence || result.GetCode() != code || !bytes.Equal(result.GetPayload(), payload) {
			t.Fatalf("action %d result = %v, want %s %v", sequence, result, code, payload)
		}
		return result.GetTick()
	}

	send(caller, 1, 7, []byte{3, 3})
	send(caller, 2, 7, []byte{99})
	send(other, 1, 7, []byte{3})
	advanceTest(t, room, 1)
	expect(caller, 1, wire.ResultCode_RESULT_CODE_REJECTED, nil)
	expect(caller, 2, wire.ResultCode_RESULT_CODE_REJECTED, nil)
	expect(other, 1, wire.ResultCode_RESULT_CODE_REJECTED, nil)
	if got := room.world.(*actionResponseWorld).calls; got != 0 || validationCalls != 2 {
		t.Fatalf("rejected actions reached gameplay %d times or ran custom validation %d times", got, validationCalls)
	}

	send(caller, 3, 7, []byte{4})
	send(caller, 4, 7, []byte{0})
	advanceTest(t, room, 1)
	cachedTick := expect(caller, 3, wire.ResultCode_RESULT_CODE_APPLIED, []byte{1, 4})
	expect(caller, 4, wire.ResultCode_RESULT_CODE_REJECTED, []byte{2, 0})
	if other.queuedReliable() != 0 {
		t.Fatal("private action replies reached the other seat")
	}

	send(caller, 5, 99, []byte{3})
	advanceTest(t, room, 1)
	expect(caller, 5, wire.ResultCode_RESULT_CODE_REJECTED, nil)
	caller.gone.Store(true)
	resumed, secondWelcome := joinTest(t, room, 3, "", welcome.ResumeToken)
	if secondWelcome.ActorId != welcome.ActorId {
		t.Fatal("resume lost the requesting seat")
	}
	send(resumed, 3, 7, []byte{9}) // A duplicate may not replace the original response.
	advanceTest(t, room, 1)
	if tick := expect(resumed, 3, wire.ResultCode_RESULT_CODE_APPLIED, []byte{1, 4}); tick != cachedTick {
		t.Fatalf("retry changed response tick %d to %d", cachedTick, tick)
	}
	if got := room.world.(*actionResponseWorld).calls; got != 2 {
		t.Fatalf("cached action was executed again: %d calls", got)
	}
	room.finish(nil)
	var replies int
	if _, err := Replay(bytes.NewReader(journal.Bytes()), makeActionResponseWorld, func(_ Tick, frame Frame) error {
		replies += len(frame.CommandResponses)
		return nil
	}); err != nil || replies != 2 {
		t.Fatalf("reply replay = %d replies, %v", replies, err)
	}
}

func TestRegisteredRoomActionsRejectBadDefinitionsAndReplies(t *testing.T) {
	validator := func(RoomMember, []byte) bool { return true }
	for _, actions := range [][]ActionRegistration{
		{{Validate: validator}},
		{{Kind: 1}},
		{{Kind: 1, Name: "invalid name", Validate: validator}},
		{{Kind: 1, PayloadBytes: []int{-1}}},
		{{Kind: 1, PayloadBytes: []int{MaxActionPayload + 1}}},
		{{Kind: 1, PayloadBytes: []int{0, 0}}},
		{{Kind: 1, Validate: validator}, {Kind: 1, Validate: validator}},
	} {
		if _, err := newRoom("responses", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeTestWorld, Actions: actions}); err == nil {
			t.Fatalf("accepted invalid action registration %+v", actions)
		}
	}
	input := TickInput{Tick: 1, Commands: []Command{{Kind: 7}}}
	for _, response := range [][][]byte{{{}, {}}, {make([]byte, MaxActionResponseBytes+1)}} {
		frame := Frame{CommandApplied: []bool{true}, CommandResponses: response}
		if _, err := normalizeFrame(frame, input, DefaultRoomConfig()); err == nil {
			t.Fatal("accepted malformed action response")
		}
	}
	empty, err := registeredActions([]ActionRegistration{})
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatal("explicit empty action list did not set the allowlist")
	}
}
