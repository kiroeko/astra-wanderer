package netcode

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"
)

type signalTestWorld struct {
	total int32
}

func (*signalTestWorld) TickRate() uint32 { return 60 }
func (*signalTestWorld) Close() error     { return nil }
func (*signalTestWorld) InitialFrame() (Frame, error) {
	return Frame{Actors: []ActorState{{ID: targetID}}}, nil
}
func (w *signalTestWorld) Step(input TickInput, _ History) (Frame, error) {
	var frame Frame
	for _, signal := range input.Signals {
		result := RoomSignalResult{}
		if signal.Name != "add" || len(signal.Payload) != 1 || signal.Payload[0] == 0 {
			result.Rejected = true
			result.Payload = []byte("amount required")
		} else {
			w.total += int32(signal.Payload[0])
			result.Payload = []byte{byte(w.total)}
			frame.Events = append(frame.Events, WorldEvent{Kind: 1, Value: w.total})
		}
		frame.SignalResults = append(frame.SignalResults, result)
	}
	frame.Actors = []ActorState{{ID: targetID, X: w.total}}
	return frame, nil
}

func makeSignalWorld([]byte) (World, error) { return &signalTestWorld{}, nil }

type signalOutcome struct {
	payload []byte
	err     error
}

func sendSignal(t *testing.T, ctx context.Context, room *Room, name string, payload []byte, pending int) <-chan signalOutcome {
	t.Helper()
	ch := make(chan signalOutcome, 1)
	go func() {
		reply, err := room.Signal(ctx, name, payload)
		ch <- signalOutcome{reply, err}
	}()
	waitForRoomCondition(t, func() bool {
		room.signals.mu.Lock()
		defer room.signals.mu.Unlock()
		return len(room.signals.pending) == pending
	}, "queue the signal")
	return ch
}

func readSignal(t *testing.T, ch <-chan signalOutcome) signalOutcome {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(2 * time.Second):
		t.Fatal("signal did not receive a result")
		return signalOutcome{}
	}
}

func TestRoomSignalOrderAndReplay(t *testing.T) {
	var journal bytes.Buffer
	names := []string{"add"}
	room, err := newRoom("signals", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeSignalWorld,
		SignalNames: names, Record: &journal, Ruleset: "signals/v1"})
	if err != nil {
		t.Fatal(err)
	}
	names[0] = "changed" // The plan should own its registry after construction.
	t.Cleanup(func() {
		if !room.Closed() {
			room.finish(nil)
		}
	})
	amount := []byte{3}
	first := sendSignal(t, t.Context(), room, "add", amount, 1)
	amount[0] = 99 // The caller does not own the sampled payload.
	second := sendSignal(t, t.Context(), room, "add", []byte{5}, 2)
	rejected := sendSignal(t, t.Context(), room, "add", nil, 3)
	advanceTest(t, room, 1)
	if result := readSignal(t, first); result.err != nil || !bytes.Equal(result.payload, []byte{3}) {
		t.Fatalf("first signal result = %+v", result)
	}
	if result := readSignal(t, second); result.err != nil || !bytes.Equal(result.payload, []byte{8}) {
		t.Fatalf("second signal result = %+v", result)
	}
	if result := readSignal(t, rejected); !errors.Is(result.err, ErrSignalRejected) || string(result.payload) != "amount required" {
		t.Fatalf("rejected signal result = %+v", result)
	}
	room.finish(nil)
	lastTick, err := Replay(bytes.NewReader(journal.Bytes()), makeSignalWorld, func(tick Tick, frame Frame) error {
		if tick == 1 && (frame.Actors[0].X != 8 || len(frame.SignalResults) != 3 ||
			!bytes.Equal(frame.SignalResults[0].Payload, []byte{3}) ||
			!bytes.Equal(frame.SignalResults[1].Payload, []byte{8}) || !frame.SignalResults[2].Rejected) {
			t.Fatalf("replay did not reproduce signals: %+v", frame)
		}
		return nil
	})
	if err != nil || lastTick != 1 {
		t.Fatalf("replay = %d, %v", lastTick, err)
	}
	invalidJournal := bytes.Replace(journal.Bytes(), []byte(`"Name":"add"`), []byte(`"Name":"ADD"`), 1)
	if last, err := Replay(bytes.NewReader(invalidJournal), makeSignalWorld, nil); last != 0 || !errors.Is(err, ErrInvalidSignal) {
		t.Fatalf("invalid signal reached replay world: tick=%d error=%v", last, err)
	}
}

func TestRoomSignalQueueAndCancelBeforeTake(t *testing.T) {
	room, err := newRoom("signals", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeSignalWorld, SignalNames: []string{"add"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.finish(nil) })
	for _, check := range []struct {
		name    string
		payload []byte
		want    error
	}{
		{"unknown", nil, ErrSignalUnsupported},
		{"UPPER CASE", nil, ErrInvalidSignal},
		{"add", make([]byte, MaxRoomSignalBytes+1), ErrInvalidSignal},
	} {
		if _, err := room.Signal(t.Context(), check.name, check.payload); !errors.Is(err, check.want) {
			t.Errorf("Signal(%q) = %v, want %v", check.name, err, check.want)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	waiting := sendSignal(t, ctx, room, "add", []byte{99}, 1)
	if result := readSignal(t, waiting); !errors.Is(result.err, context.DeadlineExceeded) {
		t.Fatalf("queued signal missed its deadline: %+v", result)
	}
	var last <-chan RoomSignalResult
	for range maxQueuedSignals - 1 {
		last, err = room.signals.enqueue(t.Context(), "add", []byte{1})
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := room.Signal(t.Context(), "add", []byte{7}); !errors.Is(err, ErrRoomBusy) {
		t.Fatalf("full queue = %v, want busy", err)
	}
	advanceTest(t, room, 1)
	if _, actors := room.State(); actors[0].X != maxQueuedSignals-1 {
		t.Fatalf("canceled request ran or queued requests were dropped: %+v", actors)
	}
	if result := <-last; result.Rejected || !bytes.Equal(result.Payload, []byte{maxQueuedSignals - 1}) {
		t.Fatalf("last queued request result = %+v", result)
	}
}

func TestRoomSignalWaitsForCommitAndTakenRequestsSurviveCancel(t *testing.T) {
	for _, cancelTaken := range []bool{false, true} {
		name := "wait for commit"
		if cancelTaken {
			name = "cancel after take"
		}
		t.Run(name, func(t *testing.T) {
			committing, release := make(chan struct{}), make(chan struct{})
			var journal bytes.Buffer
			room, err := newRoom("signals", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeSignalWorld,
				SignalNames: []string{"add"}, Record: &journal, Ruleset: "signals/v1",
				CommitEvents: func(context.Context, RoomEvents) error {
					close(committing)
					<-release
					return nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			waiting := sendSignal(t, ctx, room, "add", []byte{7}, 1)
			finished := make(chan error, 1)
			go func() { finished <- room.advance(t.Context()) }()
			released := false
			defer func() {
				if !released {
					close(release)
				}
				if err := <-finished; err != nil {
					t.Error(err)
				}
				room.finish(nil)
				last, err := Replay(bytes.NewReader(journal.Bytes()), makeSignalWorld, nil)
				if err != nil || last != 1 {
					t.Errorf("committed replay = %d, %v", last, err)
				}
			}()
			select {
			case <-committing:
			case <-time.After(2 * time.Second):
				t.Fatal("signal never reached durable commit")
			}
			select {
			case prematurely := <-waiting:
				t.Fatalf("signal replied before durable commit: %+v", prematurely)
			default:
			}
			if cancelTaken {
				cancel()
				if result := readSignal(t, waiting); !errors.Is(result.err, context.Canceled) {
					t.Fatalf("in-flight signal ignored cancellation: %+v", result)
				}
			}
			close(release)
			released = true
			if !cancelTaken {
				if result := readSignal(t, waiting); result.err != nil || !bytes.Equal(result.payload, []byte{7}) {
					t.Fatalf("committed signal did not return its result: %+v", result)
				}
			}
		})
	}
}

func TestRoomSignalCloseAndFaultReleaseWaiters(t *testing.T) {
	cause := errors.New("commit failed")
	for _, fault := range []bool{false, true} {
		room, err := newRoom("signals", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeSignalWorld, SignalNames: []string{"add"},
			CommitEvents: func(context.Context, RoomEvents) error { return cause }})
		if err != nil {
			t.Fatal(err)
		}
		waiting := sendSignal(t, t.Context(), room, "add", []byte{7}, 1)
		if fault {
			err = room.advance(t.Context())
			if !errors.Is(err, cause) {
				t.Fatalf("commit fault = %v", err)
			}
		}
		room.finish(err)
		if result := readSignal(t, waiting); !errors.Is(result.err, ErrRoomClosed) || len(result.payload) != 0 {
			t.Fatalf("failed room returned an uncommitted reply: %+v", result)
		}
		if _, err := room.Signal(t.Context(), "add", []byte{3}); !errors.Is(err, ErrRoomClosed) {
			t.Fatalf("closed room accepted a new signal: %v", err)
		}
	}
}

func TestRoomSignalRejectsUnbalancedOrOversizedWorldResults(t *testing.T) {
	input := TickInput{Tick: 1, Signals: []RoomSignal{{Name: "add"}}}
	output := Frame{SignalResults: []RoomSignalResult{{Payload: make([]byte, MaxRoomSignalBytes+1)}}}
	if _, err := normalizeFrame(output, input, DefaultRoomConfig()); err == nil {
		t.Fatal("accepted an oversized signal result")
	}
	output.SignalResults = nil
	if _, err := normalizeFrame(output, input, DefaultRoomConfig()); err == nil {
		t.Fatal("accepted a tick with a missing signal result")
	}
}
