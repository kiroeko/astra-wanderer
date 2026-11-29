package netcode

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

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

func TestCheckpointWaitsForAuthorizedOriginalSeat(t *testing.T) {
	factory := func([]byte) (World, error) {
		return &authorityTestWorld{Players: make(map[ActorID]ActorState)}, nil
	}
	opts := RoomOptions{Config: DefaultRoomConfig(), Ruleset: "checkpoint/v1", NewWorld: factory, Recovery: &RoomRecovery{}}
	const room = "resume-held"
	source, err := newRoom(room, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { source.finish(nil) })
	_, live := joinTest(t, source, 1, "live", nil)
	_, revoked := joinTest(t, source, 2, "revoked", nil)
	_, expired := joinTest(t, source, 3, "expired", nil)
	image, err := source.captureCheckpoint()
	if err != nil {
		t.Fatal(err)
	}
	saved, _ := source.State()

	cap := time.Now().Add(5 * time.Second)
	var checks []string
	opts.Recovery = &RoomRecovery{Checkpoint: image, ResumeBy: cap, CheckResume: func(_ context.Context, principal string) (bool, error) {
		checks = append(checks, principal)
		return principal == "live", nil
	}}
	replacement, err := newRoom(room, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { replacement.finish(nil) })
	if view := replacement.Occupancy(); view.Accepting || view.Reconnecting != 3 {
		t.Fatalf("unexpected occupancy while awaiting restored seats: %+v", view)
	}
	for _, seat := range replacement.seats {
		if !seat.resumeBy.Equal(cap) {
			t.Fatalf("the retained image deadline did not cap seat %d", seat.id)
		}
	}
	advanceTest(t, replacement, 17)
	if current, _ := replacement.State(); current != saved || replacement.world.(*authorityTestWorld).Tick != saved {
		t.Fatalf("the recovered world advanced from %d to %d without an accepted seat", saved, current)
	}
	if _, err := replacement.captureCheckpoint(); !errors.Is(err, ErrRoomRecoveryPending) {
		t.Fatalf("the parked authority captured a new image: %v", err)
	}

	reject := func(id Connection, token []byte, code wire.FailureCode) {
		t.Helper()
		p := newPeer(id, replacement.config.ReliableQueueSize)
		enqueue(t, replacement, p, "stranger", &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
			Version: ProtocolVersion, Room: room, ResumeToken: token,
		}}})
		advanceTest(t, replacement, 1)
		if reply := recvTest(t, p).GetFailure(); reply == nil || reply.Code != code {
			t.Fatalf("want %s, got %v", code, reply)
		}
	}
	reject(4, nil, wire.FailureCode_FAILURE_CODE_OVERLOADED)
	reject(5, make([]byte, resumeTokenBytes), wire.FailureCode_FAILURE_CODE_RESUME_EXPIRED)
	replacement.seats[ActorID(expired.ActorId)].resumeBy = time.Now().Add(-time.Second)
	reject(6, expired.ResumeToken, wire.FailureCode_FAILURE_CODE_RESUME_EXPIRED)
	reject(7, revoked.ResumeToken, wire.FailureCode_FAILURE_CODE_RESUME_EXPIRED)
	if current, _ := replacement.State(); current != saved || !slices.Equal(checks, []string{"revoked"}) ||
		replacement.Occupancy().Reconnecting != 1 {
		t.Fatalf("an invalid seat opened the checkpoint: tick %d, access checks %v, occupancy %+v",
			current, checks, replacement.Occupancy())
	}
	_, welcome := joinTest(t, replacement, 8, "", live.ResumeToken)
	if welcome.ActorId != live.ActorId || welcome.Baseline.Epoch != live.Baseline.Epoch ||
		welcome.Baseline.Tick != uint64(saved+1) || len(welcome.Baseline.Actors) != 2 ||
		!replacement.Occupancy().Accepting || !slices.Equal(checks, []string{"revoked", "live"}) {
		t.Fatalf("the authorized seat did not continue the exact checkpoint: %+v, checks %v", welcome, checks)
	}
	if _, err := replacement.captureCheckpoint(); err != nil {
		t.Fatal(err)
	}

	opts.Recovery.ResumeBy = time.Now().Add(-time.Second)
	closed, err := newRoom(room, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closed.finish(nil) })
	if err := closed.advance(t.Context()); !errors.Is(err, errRestoredRoomResumeElapsed) || closed.tick != saved {
		t.Fatalf("expired hold should close at checkpoint tick %d, got %d / %v", saved, closed.tick, err)
	}
}

func TestCheckpointRestoresLinkedSeatsOnOneBaseline(t *testing.T) {
	factory := func([]byte) (World, error) {
		return &authorityTestWorld{Players: make(map[ActorID]ActorState)}, nil
	}
	opts := RoomOptions{Config: DefaultRoomConfig(), Ruleset: "checkpoint/v1", NewWorld: factory, Recovery: &RoomRecovery{}}
	source, err := newRoom("resume-cohort", opts)
	if err != nil {
		t.Fatal(err)
	}
	defer source.finish(nil)
	_, first := joinTest(t, source, 1, "first", nil)
	_, second := joinTest(t, source, 2, "second", nil)
	offline, _ := joinTest(t, source, 3, "previously-offline", nil)
	offline.gone.Store(true)
	advanceTest(t, source, 1)
	checkpoint, err := source.captureCheckpoint()
	if err != nil {
		t.Fatal(err)
	}
	saved, _ := source.State()
	opts.Recovery = &RoomRecovery{Checkpoint: checkpoint, ResumeBy: time.Now().Add(time.Minute)}

	for _, missing := range []bool{false, true} {
		name := "staggered arrival"
		if missing {
			name = "bounded wait after reconnect"
		}
		t.Run(name, func(t *testing.T) {
			room, err := newRoom(source.Name(), opts)
			if err != nil {
				t.Fatal(err)
			}
			defer room.finish(nil)
			submitResume := func(id Connection, token []byte) *peer {
				t.Helper()
				p := newPeer(id, room.config.ReliableQueueSize)
				enqueue(t, room, p, "", &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
					Version: ProtocolVersion, Room: room.Name(), ResumeToken: token,
				}}})
				advanceTest(t, room, 1)
				return p
			}

			lead := submitResume(4, first.ResumeToken)
			cohortDeadline := room.resumeTogetherUntil
			advanceTest(t, room, 60)
			if tick, _ := room.State(); tick != saved || len(lead.reliable) != 0 || cohortDeadline.IsZero() {
				t.Fatalf("first arrival published before the cohort was ready at tick %d", tick)
			}
			if missing {
				lead.gone.Store(true)
				advanceTest(t, room, 1)
				lead = submitResume(5, first.ResumeToken)
				if room.resumeTogetherUntil != cohortDeadline {
					t.Fatal("a retried connection extended the cohort deadline")
				}
				room.resumeTogetherUntil = time.Now().Add(-time.Millisecond)
				advanceTest(t, room, 1)
			} else {
				partner := submitResume(6, second.ResumeToken)
				if welcome := recvTest(t, partner).GetWelcome(); welcome == nil || welcome.Baseline.Tick != uint64(saved+1) {
					t.Fatalf("second arrival did not get the restored baseline: %v", welcome)
				}
			}
			if welcome := recvTest(t, lead).GetWelcome(); welcome == nil || welcome.Baseline.Tick != uint64(saved+1) {
				t.Fatalf("first arrival did not get the restored baseline: %v", welcome)
			}
		})
	}
}
