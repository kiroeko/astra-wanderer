package netcode

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

type deferredTestWorld struct {
	authorityTestWorld
	Ready    map[ActorID]Tick
	Applied  []uint64
	Cooldown Tick
	Events   bool
	UsesView bool
}

func makeDeferredTestWorld([]byte) (World, error) {
	return &deferredTestWorld{authorityTestWorld: authorityTestWorld{Players: make(map[ActorID]ActorState)},
		Ready: make(map[ActorID]Tick), Cooldown: 6}, nil
}

func (w *deferredTestWorld) SaveReplayState() ([]byte, error) { return json.Marshal(w) }
func (w *deferredTestWorld) RestoreReplayState(state []byte) error {
	return json.Unmarshal(state, w)
}

func (w *deferredTestWorld) Step(input TickInput, history History) (Frame, error) {
	movement := input
	movement.Commands = nil
	frame, err := w.authorityTestWorld.Step(movement, history)
	if err != nil {
		return Frame{}, err
	}
	frame.CommandApplied = make([]bool, len(input.Commands))
	for index, command := range input.Commands {
		if w.UsesView {
			actor, found := command.ViewedActor(history, targetID, nil)
			if !found || actor.X != int32(command.ViewTick) {
				continue
			}
		}
		if command.Kind == 7 && w.Ready[command.Actor] > input.Tick {
			if ready := w.Ready[command.Actor]; command.CanDefer(input.Tick, ready) {
				if frame.CommandDeferredUntil == nil {
					frame.CommandDeferredUntil = make([]Tick, len(input.Commands))
				}
				frame.CommandDeferredUntil[index] = ready
			}
			continue
		}
		if command.Kind == 7 {
			w.Ready[command.Actor] = input.Tick + w.Cooldown
		}
		frame.CommandApplied[index] = true
		w.Applied = append(w.Applied, command.Sequence)
		if w.Events {
			frame.Events = append(frame.Events, WorldEvent{Kind: 1, Source: command.Actor})
		}
	}
	return frame, nil
}

func TestActionBufferRetainsTrustedViewPastRewindAcrossCheckpoint(t *testing.T) {
	const requestedView = 1
	config := DefaultRoomConfig()
	config.RewindTicks, config.SnapshotIntervalTicks = 2, 1
	makeWorld := func(data []byte) (World, error) {
		world, err := makeDeferredTestWorld(data)
		world.(*deferredTestWorld).UsesView = true
		return world, err
	}
	var continuation bytes.Buffer
	opts := RoomOptions{Config: config, NewWorld: makeWorld, Ruleset: "buffer-view/v1",
		Actions:  []ActionRegistration{{Kind: 7, PayloadBytes: []int{0}, BufferTime: 100 * time.Millisecond}},
		Recovery: &RoomRecovery{}}
	room, err := newRoom("retained-view", opts)
	if err != nil {
		t.Fatal(err)
	}
	p, welcome := joinTest(t, room, 1, "player", nil)
	advanceTest(t, room, 2)
	for sequence := uint64(1); sequence <= 2; sequence++ {
		enqueue(t, room, p, "", &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
			Epoch: room.epoch, Kind: 7, Sequence: sequence, IssuedTick: uint64(room.tick + 1),
			View: &wire.RenderView{FromTick: requestedView, ToTick: requestedView},
		}}})
	}
	advanceTest(t, room, 1)
	expectBufferTestReceipt(t, p, 1, 4, wire.ResultCode_RESULT_CODE_APPLIED)
	if _, sampled, _ := room.HistoricalActor(requestedView, targetID); sampled != 2 {
		t.Fatalf("ordinary rewind grew into the private buffered horizon: %d", sampled)
	}
	if _, view := room.resolveActionView(room.seats[1], &wire.Action{
		View: &wire.RenderView{FromTick: requestedView, ToTick: requestedView},
	}); view != nil {
		t.Fatal("a new packet was allowed to use an older retained view")
	}
	checkpoint, err := room.captureCheckpoint()
	if err != nil {
		t.Fatal(err)
	}
	room.finish(nil)
	saved, err := decodeRoomCheckpoint(checkpoint)
	if err != nil || len(saved.Simulation.History) != 3 || len(saved.Simulation.BufferedActors) != 1 ||
		saved.Simulation.BufferedActors[0].Tick != requestedView {
		t.Fatalf("checkpoint did not retain only the pending command's older actor frame: %+v, %v", saved, err)
	}
	opts.Recovery.Checkpoint, opts.Record = checkpoint, &continuation
	restored, err := newRoom(room.name, opts)
	if err != nil {
		t.Fatal(err)
	}
	p, _ = joinTest(t, restored, 2, "", welcome.ResumeToken)
	advanceTest(t, restored, 5)
	expectBufferTestReceipt(t, p, 2, 10, wire.ResultCode_RESULT_CODE_APPLIED)
	restored.finish(nil)
	if _, err := Replay(bytes.NewReader(continuation.Bytes()), makeWorld, nil); err != nil {
		t.Fatalf("resumed recording did not retain buffered action view: %v", err)
	}
	reader := bytes.NewReader(continuation.Bytes())
	index, err := BuildReplayIndex(reader, reader.Size(), ReplayRulesets{opts.Ruleset: makeWorld}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := index.ReadRange(9, 10, nil); err != nil {
		t.Fatalf("replay seek lost the admitted view: %v", err)
	}
}

func enqueueBufferTestAction(t *testing.T, room *Room, p *peer, kind uint32, sequence uint64) {
	t.Helper()
	enqueue(t, room, p, "", &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: room.epoch, Kind: kind, Sequence: sequence, IssuedTick: uint64(room.tick + 1),
	}}})
}

func expectBufferTestReceipt(t *testing.T, p *peer, sequence uint64, tick Tick, code wire.ResultCode) {
	t.Helper()
	result := recvTest(t, p).GetResult()
	if result.GetSequence() != sequence || result.GetTick() != uint64(tick) || result.GetCode() != code {
		t.Fatalf("expected action %d at tick %d with %s, got %v", sequence, tick, code, result)
	}
}

func TestActionBufferRetainsOriginalDecisionAcrossAuthorityCheckpoint(t *testing.T) {
	var journal bytes.Buffer
	observed := make(chan ActionHookResult, 8)
	options := RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeDeferredTestWorld, Ruleset: "buffer/v1",
		Actions: []ActionRegistration{{Kind: 7, PayloadBytes: []int{0}, BufferTime: 100 * time.Millisecond,
			Before: func(_ context.Context, _ ActionHookRequest, payload []byte) ([]byte, bool) { return payload, true },
			After:  func(_ context.Context, result ActionHookResult) { observed <- result }}, {Kind: 8, PayloadBytes: []int{0}}},
		Recovery: &RoomRecovery{}, Record: &journal}
	room, err := newRoom("buffer", options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if !room.Closed() {
			room.finish(nil)
		}
	})
	p, welcome := joinTest(t, room, 1, "original", nil)
	enqueueBufferTestAction(t, room, p, 7, 1)
	enqueueBufferTestAction(t, room, p, 7, 2)
	enqueueBufferTestAction(t, room, p, 7, 3)
	enqueueBufferTestAction(t, room, p, 8, 4)
	advanceTest(t, room, 1)
	expectBufferTestReceipt(t, p, 1, 2, wire.ResultCode_RESULT_CODE_APPLIED)
	expectBufferTestReceipt(t, p, 3, 2, wire.ResultCode_RESULT_CODE_REJECTED)
	expectBufferTestReceipt(t, p, 4, 2, wire.ResultCode_RESULT_CODE_APPLIED)
	if p.queuedReliable() != 0 {
		t.Fatal("a buffered decision was published before execution")
	}
	enqueueBufferTestAction(t, room, p, 7, 2)
	advanceTest(t, room, 1)
	if p.queuedReliable() != 0 {
		t.Fatal("retrying a buffered sequence published an early receipt")
	}
	checkpoint, err := room.captureCheckpoint()
	if err != nil {
		t.Fatal(err)
	}
	room.finish(nil)
	if _, err := Replay(bytes.NewReader(journal.Bytes()), makeDeferredTestWorld, nil); err != nil {
		t.Fatalf("recording did not replay its admission tick: %v", err)
	}

	var continuation bytes.Buffer
	options.Record = &continuation
	options.Recovery = &RoomRecovery{Checkpoint: checkpoint}
	restored, err := newRoom(room.name, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if !restored.Closed() {
			restored.finish(nil)
		}
	})
	p, resumed := joinTest(t, restored, 2, "", welcome.ResumeToken)
	if resumed.LastActionSequence != 4 {
		t.Fatalf("checkpoint dropped the admitted sequence: %d", resumed.LastActionSequence)
	}
	enqueueBufferTestAction(t, restored, p, 7, 2)
	advanceTest(t, restored, 3)
	if p.queuedReliable() != 0 {
		t.Fatal("restored deferred command executed before the planned tick")
	}
	advanceTest(t, restored, 1)
	expectBufferTestReceipt(t, p, 2, 8, wire.ResultCode_RESULT_CODE_APPLIED)
	enqueueBufferTestAction(t, restored, p, 7, 2)
	advanceTest(t, restored, 1)
	expectBufferTestReceipt(t, p, 2, 8, wire.ResultCode_RESULT_CODE_APPLIED)
	if actual := restored.world.(*deferredTestWorld).Applied; !slices.Equal(actual, []uint64{1, 4, 2}) {
		t.Fatalf("resumed command applied at incorrect order or more than once: %v", actual)
	}
	restored.finish(nil)
	if _, err := Replay(bytes.NewReader(continuation.Bytes()), makeDeferredTestWorld, nil); err != nil {
		t.Fatalf("recording did not replay its deferred execution: %v", err)
	}
}

func TestActionBufferStillExecutesAfterCompletedResultRingWraps(t *testing.T) {
	config := DefaultRoomConfig()
	config.PeerInboxSize, config.ResultHistorySize = 4, 4
	room, err := newRoom("buffer-wrap", RoomOptions{Config: config, NewWorld: makeDeferredTestWorld,
		Actions: []ActionRegistration{{Kind: 7, PayloadBytes: []int{0}, BufferTime: 100 * time.Millisecond}, {Kind: 8, PayloadBytes: []int{0}}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.finish(nil) })
	p, _ := joinTest(t, room, 1, "player", nil)
	enqueueBufferTestAction(t, room, p, 7, 1)
	enqueueBufferTestAction(t, room, p, 7, 2)
	advanceTest(t, room, 1)
	expectBufferTestReceipt(t, p, 1, 2, wire.ResultCode_RESULT_CODE_APPLIED)
	for start := uint64(3); start < 9; start += 3 {
		for seq := start; seq < start+3; seq++ {
			enqueueBufferTestAction(t, room, p, 8, seq)
		}
		advanceTest(t, room, 1)
		for seq := start; seq < start+3; seq++ {
			expectBufferTestReceipt(t, p, seq, room.tick, wire.ResultCode_RESULT_CODE_APPLIED)
		}
	}
	enqueueBufferTestAction(t, room, p, 7, 2)
	advanceTest(t, room, 3)
	if p.queuedReliable() != 0 {
		t.Fatal("wrapped deferred sequence returned an early or uncertain receipt")
	}
	advanceTest(t, room, 1)
	expectBufferTestReceipt(t, p, 2, 8, wire.ResultCode_RESULT_CODE_APPLIED)
	enqueueBufferTestAction(t, room, p, 8, 6) // Sequence 6 shares sequence 2's result slot.
	advanceTest(t, room, 1)
	expectBufferTestReceipt(t, p, 6, 4, wire.ResultCode_RESULT_CODE_APPLIED)
}

func TestActionBufferResultCheckpointCapturesExecutionReceipt(t *testing.T) {
	makeWorld := func(data []byte) (World, error) {
		world, err := makeDeferredTestWorld(data)
		world.(*deferredTestWorld).Events = true
		return world, err
	}
	var checkpoint []byte
	opts := RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeWorld, Ruleset: "buffer-result/v1",
		Actions:  []ActionRegistration{{Kind: 7, PayloadBytes: []int{0}, BufferTime: 100 * time.Millisecond}},
		Recovery: &RoomRecovery{Authority: "owner"},
		CommitEvents: func(_ context.Context, batch RoomEvents) error {
			captured, err := batch.ResultCheckpoint()
			checkpoint = captured.Data
			return err
		}}
	room, err := newRoom("durable-buffer", opts)
	if err != nil {
		t.Fatal(err)
	}
	p, welcome := joinTest(t, room, 1, "player", nil)
	enqueueBufferTestAction(t, room, p, 7, 1)
	enqueueBufferTestAction(t, room, p, 7, 2)
	advanceTest(t, room, 1)
	if len(checkpoint) == 0 {
		t.Fatal("no durable action checkpoint captured")
	}
	advanceTest(t, room, 6)
	room.finish(nil)
	opts.Recovery.Checkpoint = checkpoint
	restored, err := newRoom(room.name, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { restored.finish(nil) })
	if restored.tick != 8 {
		t.Fatalf("durable result did not capture deferred execution: %d", restored.tick)
	}
	p, _ = joinTest(t, restored, 2, "", welcome.ResumeToken)
	enqueueBufferTestAction(t, restored, p, 7, 2)
	advanceTest(t, restored, 1)
	expectBufferTestReceipt(t, p, 2, 8, wire.ResultCode_RESULT_CODE_APPLIED)
}

func TestActionBufferExpiresWithoutAnObservingSeat(t *testing.T) {
	room, err := newRoom("buffer-expiry", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeDeferredTestWorld,
		Actions: []ActionRegistration{{Kind: 7, PayloadBytes: []int{0}, BufferTime: 100 * time.Millisecond}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.finish(nil) })
	p, welcome := joinTest(t, room, 1, "player", nil)
	enqueueBufferTestAction(t, room, p, 7, 1)
	enqueueBufferTestAction(t, room, p, 7, 2)
	advanceTest(t, room, 1)
	expectBufferTestReceipt(t, p, 1, 2, wire.ResultCode_RESULT_CODE_APPLIED)
	p.gone.Store(true)
	advanceTest(t, room, 6)
	p, _ = joinTest(t, room, 2, "", welcome.ResumeToken)
	enqueueBufferTestAction(t, room, p, 7, 2)
	advanceTest(t, room, 1)
	expectBufferTestReceipt(t, p, 2, 8, wire.ResultCode_RESULT_CODE_EXPIRED)
	if actual := room.world.(*deferredTestWorld).Applied; !slices.Equal(actual, []uint64{1}) {
		t.Fatalf("offline seat executed a deferred command: %v", actual)
	}
}
