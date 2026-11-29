package netcode

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

type faultTransport struct {
	incoming chan TransportEvent
	outgoing chan TransportEvent
}

func (*faultTransport) Pump() error                 { return nil }
func (*faultTransport) Disconnect(Connection, bool) {}
func (*faultTransport) Close() error                { return nil }

func (t *faultTransport) Read() (TransportEvent, bool, error) {
	select {
	case event := <-t.incoming:
		return event, true, nil
	default:
		return TransportEvent{}, false, nil
	}
}

func (t *faultTransport) Send(id Connection, data []byte, delivery Delivery) (bool, error) {
	if delivery == Reliable {
		t.outgoing <- TransportEvent{Connection: id, Data: slices.Clone(data)}
	}
	return true, nil
}

func serverForRoomFaults(t *testing.T) (*Server, *faultTransport) {
	t.Helper()
	transport := &faultTransport{incoming: make(chan TransportEvent, 16), outgoing: make(chan TransportEvent, 16)}
	config := DefaultServerConfig(func(_ string, ticket []byte) (Admission, error) {
		return Admission{Principal: string(ticket)}, nil
	})
	server, err := NewServer(transport, config)
	if err != nil {
		t.Fatal(err)
	}
	return server, transport
}

func waitForRoomCondition(t *testing.T, ready func() bool, condition string) {
	t.Helper()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	poll := time.NewTicker(time.Millisecond)
	defer poll.Stop()
	for !ready() {
		select {
		case <-poll.C:
		case <-deadline.C:
			t.Fatalf("room did not %s before timeout", condition)
		}
	}
}

func expectRoomPanic(t *testing.T, err error, operation string, cause error) *RoomPanicError {
	t.Helper()
	var fault *RoomPanicError
	if !errors.As(err, &fault) || fault.Operation != operation || !errors.Is(err, cause) || len(fault.Stack) == 0 {
		t.Fatalf("missing diagnostic for %s: %v", operation, err)
	}
	return fault
}

type faultyTestWorld struct {
	*testWorld
	initialError error
	closeError   error
	stepHook     func(TickInput)
	closeCount   *atomic.Int32
	eventful     bool
}

func (w *faultyTestWorld) InitialFrame() (Frame, error) {
	if w.initialError != nil {
		panic(w.initialError)
	}
	return w.testWorld.InitialFrame()
}

func (w *faultyTestWorld) Step(input TickInput, history History) (Frame, error) {
	if w.stepHook != nil {
		w.stepHook(input)
	}
	frame, err := w.testWorld.Step(input, history)
	if err == nil && w.eventful {
		frame.Events = append(frame.Events, WorldEvent{Kind: 1})
	}
	return frame, err
}

func (w *faultyTestWorld) Close() error {
	if w.closeCount != nil {
		w.closeCount.Add(1)
	}
	if w.closeError != nil {
		panic(w.closeError)
	}
	return nil
}

type faultyReplayWriter struct {
	bytes.Buffer
	calls   int
	panicOn int
	cause   error
}

func (w *faultyReplayWriter) Write(data []byte) (int, error) {
	w.calls++
	if w.calls == w.panicOn {
		panic(w.cause)
	}
	return w.Buffer.Write(data)
}

func TestRoomStartupPanicsReleaseRegistrationAndResources(t *testing.T) {
	cause := errors.New("creation panicked")
	closeCause := errors.New("close panicked")
	server, _ := serverForRoomFaults(t)
	t.Cleanup(func() { _ = server.Close() })
	options := RoomOptions{Config: DefaultRoomConfig(), NewWorld: func([]byte) (World, error) { panic(cause) }}
	room, err := server.AddRoom("failing", options)
	if room != nil {
		t.Fatal("faulty factory returned a room")
	}
	expectRoomPanic(t, err, "create world", cause)

	var closes atomic.Int32
	options.NewWorld = func([]byte) (World, error) {
		return &faultyTestWorld{initialError: cause, closeError: closeCause, closeCount: &closes}, nil
	}
	room, err = server.AddRoom("failing", options)
	if room != nil || closes.Load() != 1 || !errors.Is(err, closeCause) {
		t.Fatalf("initializer cleanup did not retain both errors: room=%v closes=%d error=%v", room, closes.Load(), err)
	}
	expectRoomPanic(t, err, "initialize world frame", cause)

	options.Record = &faultyReplayWriter{panicOn: 1, cause: cause}
	options.Ruleset = "fault-test/v1"
	options.NewWorld = func([]byte) (World, error) {
		return &faultyTestWorld{testWorld: &testWorld{}, closeCount: &closes}, nil
	}
	room, err = server.AddRoom("failing", options)
	if room != nil || closes.Load() != 2 {
		t.Fatalf("failed replay creation did not release world: room=%v closes=%d", room, closes.Load())
	}
	expectRoomPanic(t, err, "write replay header", cause)

	room, err = server.AddRoom("failing", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeTestWorld})
	if err != nil || room == nil {
		t.Fatalf("room name remained reserved after failed startup: %v", err)
	}
}

func TestRoomStepPanicClosesOnlyItsRoom(t *testing.T) {
	server, transport := serverForRoomFaults(t)
	cause := errors.New("simulation panicked")
	closeCause := errors.New("close panicked")
	var armed atomic.Bool
	var closes atomic.Int32
	var journal bytes.Buffer
	config := DefaultRoomConfig()
	faulty, err := server.AddRoom("failing", RoomOptions{Config: config, Record: &journal, Ruleset: "fault-test/v1",
		NewWorld: func([]byte) (World, error) {
			return &faultyTestWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)}, closeError: closeCause,
				closeCount: &closes, stepHook: func(TickInput) {
					if armed.Load() {
						panic(cause)
					}
				}}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	healthy, err := server.AddRoom("healthy", RoomOptions{Config: config, NewWorld: makeTestWorld})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() { result <- server.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-result:
			if err != nil {
				t.Errorf("server run failed: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("server did not finish")
		}
	})

	join := func(connection Connection, name string) {
		transport.incoming <- TransportEvent{Connection: connection, Kind: Connected}
		transport.incoming <- TransportEvent{Connection: connection, Kind: Message, Data: packetBytes(&wire.Packet{
			Body: &wire.Packet_Join{Join: &wire.Join{Version: ProtocolVersion, Room: name, Ticket: []byte(name)}},
		})}
	}
	nextPacket := func(connection Connection) *wire.Packet {
		select {
		case event := <-transport.outgoing:
			var packet wire.Packet
			if err := proto.Unmarshal(event.Data, &packet); err != nil || event.Connection != connection {
				t.Fatalf("unexpected reliable packet: connection=%d packet=%v error=%v", event.Connection, &packet, err)
			}
			return &packet
		case <-time.After(2 * time.Second):
			t.Fatalf("connection %d did not receive a reliable packet", connection)
			return nil
		}
	}
	join(1, "healthy")
	if packet := nextPacket(1); packet.GetWelcome() == nil {
		t.Fatalf("healthy room rejected join: %v", packet)
	}
	join(2, "failing")
	if packet := nextPacket(2); packet.GetWelcome() == nil {
		t.Fatalf("faulty room rejected join before the error: %v", packet)
	}
	armed.Store(true)
	waitForRoomCondition(t, faulty.Closed, "close after its simulation panicked")
	fault := expectRoomPanic(t, faulty.Err(), "step world", cause)
	if !errors.Is(faulty.Err(), closeCause) || closes.Load() != 1 {
		t.Fatalf("faulty room lost cleanup error or closed twice: %v (%d closes)", faulty.Err(), closes.Load())
	}
	lastGood, _ := faulty.State()
	report, replayErr := ReplayPrefix(bytes.NewReader(journal.Bytes()), makeTestWorld, nil)
	if fault.Tick != lastGood+1 || replayErr != nil || report.Complete || report.LastTick != lastGood {
		t.Fatalf("faulting tick or footer made it into the trusted replay: fault=%d tick=%d replay=%+v error=%v",
			fault.Tick, lastGood, report, replayErr)
	}
	if packet := nextPacket(2); packet.GetFailure().GetCode() != wire.FailureCode_FAILURE_CODE_ROOM_FAILED {
		t.Fatalf("faulty room client did not get room-failed code: %v", packet)
	}
	before, _ := healthy.State()
	waitForRoomCondition(t, func() bool {
		tick, _ := healthy.State()
		return tick > before
	}, "continue the healthy room's simulation")
	if err := server.RemoveRoom("failing"); !errors.Is(err, cause) {
		t.Fatalf("room removal did not report cause: %v", err)
	}
	join(3, "healthy")
	if packet := nextPacket(3); packet.GetFailure().GetCode() != wire.FailureCode_FAILURE_CODE_IDENTITY_IN_USE {
		t.Fatalf("healthy room did not continue servicing new inputs: %v", packet)
	}
	var authoritative atomic.Bool
	authoritative.Store(true)
	replacement, err := server.AddRoom("failing", RoomOptions{Config: config, NewWorld: makeTestWorld, Active: authoritative.Load})
	if err != nil || replacement == nil {
		t.Fatalf("name did not become available after removing failed room: %v", err)
	}
	join(4, "failing")
	if packet := nextPacket(4); packet.GetWelcome() == nil {
		t.Fatalf("replacement room rejected join: %v", packet)
	}
	authoritative.Store(false)
	if packet := nextPacket(4); packet.GetFailure().GetCode() != wire.FailureCode_FAILURE_CODE_ROOM_AUTHORITY_LOST {
		t.Fatalf("loss of authority did not tell the peer to recover its original seat: %v", packet)
	}
}

func TestRoomHookAndReplayWriterPanics(t *testing.T) {
	cause := errors.New("callback panicked")
	config := DefaultRoomConfig()
	journal := &faultyReplayWriter{panicOn: 2, cause: cause}
	eventfulWorld := func([]byte) (World, error) {
		return &faultyTestWorld{testWorld: &testWorld{}, eventful: true}, nil
	}
	for _, test := range []struct {
		name      string
		operation string
		lastTick  Tick
		options   RoomOptions
	}{
		{"active", "check room activity", 0, RoomOptions{Config: config, NewWorld: makeTestWorld, Active: func() bool { panic(cause) }}},
		{"commit", "commit room events", 0, RoomOptions{Config: config, NewWorld: eventfulWorld,
			CommitEvents: func(context.Context, RoomEvents) error { panic(cause) }}},
		{"observe", "observe room events", 1, RoomOptions{Config: config, NewWorld: eventfulWorld,
			ObserveEvents: func(RoomEvents) error { panic(cause) }}},
		{"writer", "write replay tick", 0, RoomOptions{Config: config, NewWorld: makeTestWorld, Record: journal,
			Ruleset: "fault-test/v1", RecordQueueSize: 8}},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, _ := serverForRoomFaults(t)
			room, err := server.AddRoom("failing", test.options)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			result := make(chan error, 1)
			go func() { result <- server.Run(ctx) }()
			t.Cleanup(func() {
				cancel()
				select {
				case err := <-result:
					expectRoomPanic(t, err, test.operation, cause)
				case <-time.After(2 * time.Second):
					t.Error("server did not finish")
				}
			})
			if test.name == "writer" {
				waitForRoomCondition(t, func() bool { return room.RecordingError() != nil }, "report its replay writer error")
				expectRoomPanic(t, room.RecordingError(), test.operation, cause)
				before, _ := room.State()
				waitForRoomCondition(t, func() bool {
					tick, _ := room.State()
					return tick > before
				}, "continue after recording stopped")
			} else {
				waitForRoomCondition(t, room.Closed, "close after its callback panicked")
				expectRoomPanic(t, room.Err(), test.operation, cause)
				if tick, _ := room.State(); tick != test.lastTick {
					t.Fatalf("last committed tick = %d, want %d", tick, test.lastTick)
				}
			}
		})
	}
}
