package netcode

import (
	"bytes"
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

type terminationTestWorld struct {
	World
	term func(RoomTermination)
}

func (w terminationTestWorld) Step(input TickInput, history History) (Frame, error) {
	frame, err := w.World.Step(input, history)
	if input.Termination != nil {
		w.term(*input.Termination)
		frame.Events = append(frame.Events, WorldEvent{Kind: 17, Value: int32(input.Termination.DeadlineTick),
			Payload: []byte(input.Termination.Reason)})
	}
	return frame, err
}

func terminationWorldFactory(observer func(RoomTermination)) WorldFactory {
	return func(initial []byte) (World, error) {
		world, err := makeTestWorld(initial)
		return terminationTestWorld{World: world, term: observer}, err
	}
}

func runTerminationTestServer(t *testing.T, server *Server, room *Room) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_ = server.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-ended:
		case <-time.After(2 * time.Second):
			t.Error("test transport did not stop")
		}
	})
	waitForRoomCondition(t, room.started.Load, "start")
}

func TestPlannedRoomTerminationCommitsAndReplays(t *testing.T) {
	server, _ := serverForRoomFaults(t)
	notices := make(chan RoomTermination, 4)
	committed := make(chan RoomEvents, 4)
	var journal bytes.Buffer
	room, err := server.AddRoom("planned-close", RoomOptions{
		Config: DefaultRoomConfig(), NewWorld: terminationWorldFactory(func(notice RoomTermination) { notices <- notice }),
		Record: &journal, Ruleset: "termination/v1",
		CommitEvents: func(ctx context.Context, events RoomEvents) error {
			deadline, set := ctx.Deadline()
			if !set || !time.Now().Before(deadline) {
				return errors.New("terminal event was not given a bounded commit context")
			}
			committed <- events
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	runTerminationTestServer(t, server, room)
	deadline := time.Now().Add(350 * time.Millisecond)
	if err := room.BeginTermination(RoomTerminationClosed, deadline); err != nil {
		t.Fatal(err)
	}
	if err := room.BeginTermination(RoomTerminationHostShutdown, time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if room.Occupancy().Accepting {
		t.Fatal("planned close still accepts new reservations")
	}
	var event RoomEvents
	select {
	case event = <-committed:
	case <-time.After(2 * time.Second):
		t.Fatal("world termination did not enter the normal commit path")
	}
	now, _ := room.State()
	var notice RoomTermination
	select {
	case notice = <-notices:
	default:
		t.Fatal("no deterministic termination notice")
	}
	if event.Room != room.Name() || event.Epoch != room.Epoch() || len(event.Events) != 1 ||
		string(event.Events[0].Payload) != string(RoomTerminationClosed) || notice.Reason != RoomTerminationClosed ||
		notice.DeadlineTick < event.Tick || notice.DeadlineTick >= event.Tick+Tick(30) {
		t.Fatalf("invalid or replaced grace notice: %+v %+v", notice, event)
	}
	select {
	case <-room.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("planned room missed its close deadline")
	}
	if room.Err() != nil || room.tick <= max(now, event.Tick) || room.tick > notice.DeadlineTick ||
		len(notices) != 0 || len(committed) != 0 {
		t.Fatalf("room stopped too soon or delivered more than once: %d, %v", room.tick, room.Err())
	}
	replayed := 0
	tick, err := Replay(bytes.NewReader(journal.Bytes()), terminationWorldFactory(func(replay RoomTermination) {
		replayed++
		if replay != notice {
			t.Fatalf("replay changed the announced deadline: %+v vs %+v", replay, notice)
		}
	}), nil)
	if err != nil || tick != room.tick || replayed != 1 {
		t.Fatalf("planned close did not produce a clean replay: tick=%d replayed=%d err=%v", tick, replayed, err)
	}
}

func TestPlannedRoomTerminationPreservesImmediateFaults(t *testing.T) {
	panicCause := errors.New("world cleanup panic")
	for _, failure := range []string{"lease lost", "force close", "commit timeout", "world panic"} {
		t.Run(failure, func(t *testing.T) {
			server, _ := serverForRoomFaults(t)
			var active atomic.Bool
			active.Store(true)
			delivered := make(chan struct{})
			continueStep := make(chan struct{})
			var commits atomic.Int64
			options := RoomOptions{Config: DefaultRoomConfig(), Active: active.Load,
				NewWorld: terminationWorldFactory(func(RoomTermination) {
					close(delivered)
					if failure == "world panic" {
						panic(panicCause)
					}
					if failure == "lease lost" || failure == "force close" {
						<-continueStep // Freeze the terminal step before its commit fence.
					}
				}),
				CommitEvents: func(ctx context.Context, _ RoomEvents) error {
					commits.Add(1)
					<-ctx.Done()
					return ctx.Err()
				},
			}
			room, err := server.AddRoom("failure", options)
			if err != nil {
				t.Fatal(err)
			}
			runTerminationTestServer(t, server, room)
			if err := room.BeginTermination(RoomTerminationHostShutdown, time.Now().Add(250*time.Millisecond)); err != nil {
				t.Fatal(err)
			}
			select {
			case <-delivered:
			case <-time.After(2 * time.Second):
				close(continueStep)
				t.Fatal("deadline was not observed")
			}
			if failure == "lease lost" {
				active.Store(false)
			}
			if failure == "force close" {
				// Stop through the production registry while the plan is in progress.
				stopped := make(chan error, 1)
				go func() { stopped <- server.Close() }()
				select {
				case <-server.runCtx.Done():
					close(continueStep)
				case <-time.After(2 * time.Second):
					close(continueStep)
					t.Fatal("server did not cancel the room loop")
				}
				select {
				case err := <-stopped:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("force close did not stop the planned room")
				}
			} else {
				close(continueStep)
			}
			select {
			case <-room.Done():
			case <-time.After(2 * time.Second):
				t.Fatal("failed room did not close")
			}
			switch failure {
			case "commit timeout":
				if !errors.Is(room.Err(), context.DeadlineExceeded) || commits.Load() != 1 {
					t.Fatalf("commit escaped its deadline: %v, %d", room.Err(), commits.Load())
				}
			case "world panic":
				expectRoomPanic(t, room.Err(), "step world", panicCause)
			default:
				if room.Err() != nil || commits.Load() != 0 {
					t.Fatalf("termination published an effect after stop: %v, %d", room.Err(), commits.Load())
				}
			}
		})
	}
}
