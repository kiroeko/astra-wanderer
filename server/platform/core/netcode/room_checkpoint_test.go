package netcode

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

type authorityTestWorld struct {
	Tick    Tick
	Players map[ActorID]ActorState
}

func (*authorityTestWorld) TickRate() uint32                       { return 60 }
func (*authorityTestWorld) Close() error                           { return nil }
func (w *authorityTestWorld) SaveReplayState() ([]byte, error)     { return json.Marshal(w) }
func (w *authorityTestWorld) RestoreReplayState(data []byte) error { return json.Unmarshal(data, w) }
func (w *authorityTestWorld) InitialFrame() (Frame, error) {
	frame := Frame{Actors: []ActorState{{ID: targetID, X: int32(w.Tick)}}}
	for _, actor := range w.Players {
		frame.Actors = append(frame.Actors, actor)
	}
	return frame, nil
}
func (w *authorityTestWorld) Step(input TickInput, history History) (Frame, error) {
	w.Tick = input.Tick
	for _, seat := range input.Seats {
		if seat.Join {
			w.Players[seat.Actor] = ActorState{ID: seat.Actor, MoveUnitsPerTick: 1}
		} else {
			delete(w.Players, seat.Actor)
		}
	}
	for _, player := range input.Players {
		actor := w.Players[player.Actor]
		actor.X += player.Move.X
		w.Players[player.Actor] = actor
	}
	frame, _ := w.InitialFrame()
	for _, action := range input.Commands {
		state, sampled, found := history.ActorAt(action.ViewTick, targetID)
		frame.CommandApplied = append(frame.CommandApplied, found && state.X == int32(sampled))
	}
	return frame, nil
}

func TestRoomCheckpointRestoresSeatsReceiptsHistoryAndReplaySegment(t *testing.T) {
	factory := func([]byte) (World, error) {
		return &authorityTestWorld{Players: make(map[ActorID]ActorState)}, nil
	}
	opts := RoomOptions{Config: DefaultRoomConfig(), Ruleset: "checkpoint/v1", NewWorld: factory, Recovery: &RoomRecovery{}}
	original, err := newRoom("trial", opts)
	if err != nil {
		t.Fatal(err)
	}
	const name = "player"
	p, welcome := joinTest(t, original, 1, name, nil)
	epoch := welcome.Baseline.Epoch
	enqueue(t, original, p, "", &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{Epoch: epoch, Sequence: 6, X: 1}}})
	input := &wire.InputBatch{Epoch: epoch, FirstSequence: 1, Samples: []*wire.InputSample{{ClientTick: 1}}}
	enqueue(t, original, p, "", &wire.Packet{Body: &wire.Packet_Inputs{Inputs: input}})
	attack := &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{Epoch: epoch, Sequence: 1, Kind: 9, IssuedTick: 1}}}
	enqueue(t, original, p, "", attack)
	advanceTest(t, original, 1)
	result := recvTest(t, p).GetResult()
	if result == nil || result.Code != wire.ResultCode_RESULT_CODE_APPLIED {
		t.Fatalf("expected action receipt, got %v", result)
	}
	advanceTest(t, original, 27)
	checkpointTick, expected := original.State()
	data, err := original.captureCheckpoint()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, welcome.ResumeToken) || bytes.Contains(data, []byte(base64.StdEncoding.EncodeToString(welcome.ResumeToken))) {
		t.Fatal("checkpoint contains raw resume credentials")
	}
	original.finish(nil)

	var journal bytes.Buffer
	opts.Record, opts.Recovery = &journal, &RoomRecovery{Checkpoint: data}
	if wronglyNamed, err := newRoom("another", opts); err == nil {
		wronglyNamed.finish(nil)
		t.Fatal("new room accepted another room's authority checkpoint")
	}
	replacement, err := newRoom(original.Name(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if tick, actual := replacement.State(); tick != checkpointTick || frameDigest(Frame{Actors: actual}) != frameDigest(Frame{Actors: expected}) {
		t.Fatalf("restored different authority: %d %v, want %d %v", tick, actual, checkpointTick, expected)
	}
	if restored := replacement.Members(); len(restored) != 1 || restored[0].State != MemberReconnecting {
		t.Fatalf("restored different seats: %+v", restored)
	}
	state, tick, found := replacement.HistoricalActor(checkpointTick-4, targetID)
	if !found || tick != checkpointTick-4 || state.X != int32(tick) {
		t.Fatalf("restored different rewind sample: %+v, %v, %v", state, tick, found)
	}
	p, resumed := joinTest(t, replacement, 2, "", welcome.ResumeToken)
	if resumed.ActorId != welcome.ActorId || resumed.Baseline.Epoch != epoch || resumed.LastActionSequence != 1 ||
		resumed.Baseline.LastMoveSequence != 6 || resumed.Baseline.LastInputSequence != 1 ||
		!bytes.Equal(resumed.ResumeToken, welcome.ResumeToken) {
		t.Fatalf("restored different resume baseline: %+v", resumed)
	}
	enqueue(t, replacement, p, "", attack)
	advanceTest(t, replacement, 2)
	actual := recvTest(t, p).GetResult()
	if actual == nil || actual.Code != result.Code || actual.Tick != result.Tick || actual.Sequence != result.Sequence {
		t.Fatalf("duplicate command lost its original receipt: %v, want %v", actual, result)
	}
	lastTick, _ := replacement.State()
	replacement.finish(nil)
	if bytes.Contains(journal.Bytes(), []byte("ResumeHash")) || bytes.Contains(journal.Bytes(), []byte("Principal")) {
		t.Fatal("replay segment leaked seat credential metadata")
	}
	rules := ReplayRulesets{opts.Ruleset: factory}
	replayed, err := rules.Verify(bytes.NewReader(journal.Bytes()), nil, false)
	if err != nil || replayed.FirstTick != checkpointTick || replayed.LastTick != lastTick || !replayed.Complete {
		t.Fatalf("restored replay range is incorrect: %+v, %v", replayed, err)
	}
	indexed, err := BuildReplayIndex(bytes.NewReader(journal.Bytes()), int64(journal.Len()), rules, 30)
	if err != nil {
		t.Fatal(err)
	}
	if err := indexed.ReadRange(checkpointTick, lastTick, nil); err != nil {
		t.Fatal(err)
	}
	views, err := BuildReplayViews(bytes.NewReader(journal.Bytes()), rules, t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer views.Close()
	if _, err := views.FrameAt(checkpointTick); err != nil {
		t.Fatal(err)
	}
	if _, err := views.FrameAt(checkpointTick - 1); err == nil {
		t.Fatal("restored recording reported a frame before its base tick")
	}
}
