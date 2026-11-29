package netcode

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

const targetID ActorID = 1 << 31

type testWorld struct {
	players map[ActorID]ActorState
}

func makeTestWorld([]byte) (World, error) {
	return &testWorld{players: make(map[ActorID]ActorState)}, nil
}

func (*testWorld) TickRate() uint32 { return 60 }
func (*testWorld) Close() error     { return nil }

func (*testWorld) InitialFrame() (Frame, error) {
	return Frame{Actors: []ActorState{{ID: targetID}}}, nil
}

func (w *testWorld) Step(input TickInput, history History) (Frame, error) {
	frame := Frame{
		Actors:         []ActorState{{ID: targetID, X: int32(input.Tick) * 10}},
		CommandApplied: make([]bool, len(input.Commands)),
	}
	for _, change := range input.Seats {
		if change.Join {
			x := int32(20)
			if len(change.Initial) == 1 {
				x = int32(change.Initial[0])
			}
			w.players[change.Actor] = ActorState{ID: change.Actor, X: x, MoveUnitsPerTick: 10}
		} else {
			delete(w.players, change.Actor)
		}
	}
	for _, player := range input.Players {
		actor := w.players[player.Actor]
		actor.X += 10 * player.Move.X
		actor.Z += 10 * player.Move.Z
		w.players[player.Actor] = actor
		frame.Actors = append(frame.Actors, actor)
	}
	for i, cmd := range input.Commands {
		if cmd.Kind == 1 {
			target, sampled, ok := history.ActorAt(cmd.ViewTick, targetID)
			if sampled != cmd.ViewTick {
				return Frame{}, fmt.Errorf("view tick wasn't clamped before entering the world")
			}
			if ok && target.X == w.players[cmd.Actor].X {
				frame.CommandApplied[i] = true
				frame.Events = append(frame.Events, WorldEvent{Kind: 1, Source: cmd.Actor, Target: targetID})
			}
		}
	}
	return frame, nil
}

func enqueue(t testing.TB, room *Room, p *peer, principal string, packet *wire.Packet) {
	t.Helper()
	if !room.submit(roomInput{peer: p, packet: packet, admission: Admission{Principal: principal}}) {
		t.Fatal("room rejected inbox input")
	}
}

func advanceTest(t testing.TB, room *Room, count int) {
	t.Helper()
	for range count {
		if err := room.advance(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func recvTest(t testing.TB, p *peer) *wire.Packet {
	t.Helper()
	var data []byte
	select {
	case data = <-p.reliable:
	default:
		select {
		case data = <-p.pages:
		default:
			t.Fatal("no reliable packet")
		}
	}
	var out wire.Packet
	if err := proto.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return &out
}

func joinTest(t testing.TB, room *Room, id Connection, principal string, token []byte) (*peer, *wire.Welcome) {
	t.Helper()
	p := newPeer(id, room.config.ReliableQueueSize)
	enqueue(t, room, p, principal, &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
		Version: ProtocolVersion, Room: room.name, ResumeToken: token,
	}}})
	advanceTest(t, room, 1)
	packet := recvTest(t, p)
	if packet.GetWelcome() == nil {
		t.Fatalf("join failed: %v", packet)
	}
	return p, packet.GetWelcome()
}

func TestDurableEventFailureStopsBeforePublication(t *testing.T) {
	var journal bytes.Buffer
	var captured RoomEvents
	room, err := newRoom("commit", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeTestWorld, Ruleset: "test/v1", Record: &journal,
		CommitEvents: func(_ context.Context, batch RoomEvents) error {
			captured = batch
			return context.DeadlineExceeded
		},
		ObserveEvents: func(RoomEvents) error { t.Fatal("uncommitted frame reached observer"); return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	p, welcome := joinTest(t, room, 1, "alice", nil)
	checkpoint := &ActorCheckpoint{}
	room.seats[ActorID(welcome.ActorId)].checkpoint = checkpoint
	advanceTest(t, room, 1)
	beforeCheckpoint, beforeSnapshot, journalSize := checkpoint.state.Load(), p.snapshot.Load(), journal.Len()
	enqueue(t, room, p, "", &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: room.epoch, Sequence: 1, Kind: 1, IssuedTick: 3,
	}}})
	err = room.advance(t.Context())
	if !errors.Is(err, context.DeadlineExceeded) || captured.Tick != 3 || len(captured.Events) != 1 ||
		len(captured.Members) != 1 || captured.Members[0].Principal != "alice" || captured.OccurredAt.IsZero() {
		t.Fatalf("missing durable boundary or wrong membership: %v, %+v", err, captured)
	}
	room.finish(err)
	if tick, _ := room.State(); tick != 2 || room.tick != 2 || journal.Len() != journalSize ||
		checkpoint.state.Load() != beforeCheckpoint || p.snapshot.Load() != beforeSnapshot || p.queuedReliable() != 0 {
		t.Fatal("uncommitted frame leaked through state, checkpoint, replay or transport")
	}
}

func TestRoomHistoryReconnectAndReplay(t *testing.T) {
	config := DefaultRoomConfig()
	config.SnapshotIntervalTicks = 1
	config.RewindTicks = 2
	config.MaxActionAgeTicks = 6
	config.ResumeTicks = 4
	var journal bytes.Buffer
	room, err := newRoom("test", RoomOptions{Config: config, NewWorld: makeTestWorld, Ruleset: "test/v1", Record: &journal})
	if err != nil {
		t.Fatal(err)
	}
	p, welcome := joinTest(t, room, 1, "alice", nil)
	advanceTest(t, room, 3) // Authoritative history is now [2, 4].
	old, tick, ok := room.HistoricalActor(0, targetID)
	if !ok || tick != 2 || old.X != 20 {
		t.Fatalf("bad bounded history: %+v at %d", old, tick)
	}
	action := func(seq uint64, issued Tick) *wire.Packet {
		return &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
			Epoch: room.epoch, Sequence: seq, Kind: 1, IssuedTick: uint64(issued), View: &wire.RenderView{FromTick: 2, ToTick: 2},
		}}}
	}
	enqueue(t, room, p, "", action(1, 5))
	enqueue(t, room, p, "", action(1, 5))
	advanceTest(t, room, 1)
	packet := recvTest(t, p)
	result := packet.GetResult()
	if result.GetCode() != wire.ResultCode_RESULT_CODE_APPLIED || result.GetTick() != 5 {
		t.Fatalf("historic hit was not applied: %v", result)
	}
	packet = recvTest(t, p)
	if len(packet.GetEvents().GetItems()) != 1 || p.queuedReliable() != 0 {
		t.Fatal("same command was resolved or applied more than once")
	}

	p.gone.Store(true)
	advanceTest(t, room, 1)
	resumed, baseline := joinTest(t, room, 2, "", welcome.ResumeToken)
	if baseline.ActorId != welcome.ActorId || baseline.Baseline.Epoch != welcome.Baseline.Epoch ||
		baseline.LastActionSequence != 1 {
		t.Fatalf("resume changed seat: %v", baseline)
	}
	enqueue(t, room, resumed, "", action(1, 5))
	enqueue(t, room, resumed, "", action(3, 8))
	enqueue(t, room, resumed, "", action(2, 1)) // Too old for tick 8.
	advanceTest(t, room, 1)
	want := []wire.ResultCode{wire.ResultCode_RESULT_CODE_APPLIED, wire.ResultCode_RESULT_CODE_OUT_OF_ORDER,
		wire.ResultCode_RESULT_CODE_EXPIRED}
	for i, code := range want {
		packet := recvTest(t, resumed)
		if packet.GetResult().GetCode() != code {
			t.Fatalf("reply %d = %v, want %v", i, packet, code)
		}
	}
	resumed.gone.Store(true)
	advanceTest(t, room, int(config.ResumeTicks)+1)
	stale := newPeer(3, config.ReliableQueueSize)
	enqueue(t, room, stale, "", &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
		ResumeToken: welcome.ResumeToken,
	}}})
	advanceTest(t, room, 1)
	packet = recvTest(t, stale)
	if packet.GetFailure().GetCode() != wire.FailureCode_FAILURE_CODE_RESUME_EXPIRED {
		t.Fatalf("expired token was accepted: %v", packet)
	}
	_, replacement := joinTest(t, room, 4, "alice", nil)
	if replacement.ActorId == welcome.ActorId {
		t.Fatal("expired actor ID was reused")
	}

	end, _ := room.State()
	room.finish(nil)
	hits := 0
	lastTick, err := Replay(bytes.NewReader(journal.Bytes()), makeTestWorld, func(_ Tick, frame Frame) error {
		hits += len(frame.Events)
		return nil
	})
	if err != nil || lastTick != end || hits != 1 {
		t.Fatalf("replay tick=%d, hits=%d, error=%v", lastTick, hits, err)
	}
	cut := bytes.LastIndex(journal.Bytes()[:journal.Len()-1], []byte("\n"))
	if _, err := Replay(bytes.NewReader(journal.Bytes()[:cut+1]), makeTestWorld, nil); err == nil {
		t.Fatal("accepted a truncated recording")
	}
}

func TestAdmissionCopiesAndRecordsInitialActorData(t *testing.T) {
	var journal bytes.Buffer
	room, err := newRoom("test", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeTestWorld, Ruleset: "test/v1", Record: &journal})
	if err != nil {
		t.Fatal(err)
	}
	initial := []byte{42}
	server := &Server{
		rooms: map[string]*Room{"test": room},
		config: DefaultServerConfig(func(_ string, _ []byte) (Admission, error) {
			return Admission{Principal: "player", ActorData: initial}, nil
		}),
	}
	p := newPeer(1, 1)
	server.receive(p, packetBytes(&wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
		Version: ProtocolVersion, Room: "test",
	}}}), false)
	initial[0] = 5
	advanceTest(t, room, 1)
	welcome := recvTest(t, p).GetWelcome()
	if welcome.GetBaseline().GetActors()[0].X != 42 {
		t.Fatal("seat initialization was not copied from admission")
	}
	room.finish(nil)
	if _, err := Replay(bytes.NewReader(journal.Bytes()), makeTestWorld, nil); err != nil {
		t.Fatal(err)
	}
}

func TestDuplicateIdentityLeavesOtherSeatAvailable(t *testing.T) {
	config := DefaultRoomConfig()
	config.MaxPlayers = 2
	room, err := newRoom("test", RoomOptions{Config: config, NewWorld: makeTestWorld})
	if err != nil {
		t.Fatal(err)
	}
	defer room.finish(nil)

	first, firstWelcome := joinTest(t, room, 1, "local-player", nil)
	duplicate := newPeer(2, config.ReliableQueueSize)
	enqueue(t, room, duplicate, "local-player", &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{}}})
	advanceTest(t, room, 1)
	failure := recvTest(t, duplicate).GetFailure()
	if failure.GetCode() != wire.FailureCode_FAILURE_CODE_IDENTITY_IN_USE {
		t.Fatalf("duplicate identity returned %v", failure)
	}
	_, secondWelcome := joinTest(t, room, 3, "local-player-2", nil)
	if first.gone.Load() || firstWelcome.ActorId == secondWelcome.ActorId {
		t.Fatal("joining the remaining seat changed the first player's identity")
	}
}

func TestEightPlayersAndBoundedQueues(t *testing.T) {
	config := DefaultRoomConfig()
	room, err := newRoom("eight", RoomOptions{Config: config, NewWorld: makeTestWorld})
	if err != nil {
		t.Fatal(err)
	}
	defer room.finish(nil)
	peers := make([]*peer, 0, 8)
	for i := 1; i <= 8; i++ {
		p, _ := joinTest(t, room, Connection(i), fmt.Sprintf("player-%d", i), nil)
		peers = append(peers, p)
	}
	rejected := newPeer(9, config.ReliableQueueSize)
	enqueue(t, room, rejected, "ninth", &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{}}})
	advanceTest(t, room, 1)
	packet := recvTest(t, rejected)
	if packet.GetFailure().GetCode() != wire.FailureCode_FAILURE_CODE_ROOM_FULL {
		t.Fatalf("ninth player admitted: %v", packet)
	}

	move := func(epoch, seq uint64, x int32) *wire.Packet {
		return &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{Epoch: epoch, Sequence: seq, X: x}}}
	}
	for _, p := range peers {
		enqueue(t, room, p, "", move(room.epoch, 10, 1))
		enqueue(t, room, p, "", move(room.epoch, 9, -1))
		enqueue(t, room, p, "", move(room.epoch^1, 11, -1))
	}
	advanceTest(t, room, 1)
	_, actors := room.State()
	for _, actor := range actors[:8] {
		if actor.X != 30 {
			t.Fatalf("processed stale movement: %+v", actor)
		}
	}
	for range config.PeerInboxSize {
		enqueue(t, room, peers[0], "", move(room.epoch, 10, 1))
	}
	if room.submit(roomInput{peer: peers[0], packet: move(room.epoch, 11, 1)}) {
		t.Fatal("per-peer inbox overflow")
	}
	advanceTest(t, room, int(config.MoveTimeoutTicks)+1)
	_, before := room.State()
	advanceTest(t, room, int(config.SnapshotIntervalTicks))
	tick, after := room.State()
	if before[0].X != after[0].X {
		t.Fatal("missing movement did not return to neutral")
	}
	snapshot := peers[0].snapshot.Load()
	if snapshot == nil || proto.Unmarshal(snapshot.data, packet) != nil ||
		packet.GetSnapshot().GetTick() < uint64(tick)-uint64(config.SnapshotIntervalTicks) {
		t.Fatal("unreliable outbox retained an older snapshot")
	}
	for range config.ReliableQueueSize + 1 {
		peers[0].sendReliable([]byte{1})
	}
	if !peers[0].gone.Load() || peers[1].gone.Load() {
		t.Fatal("congestion was not isolated to the slow connection")
	}
}

func BenchmarkRoomTickEightPlayers(b *testing.B) {
	config := DefaultRoomConfig()
	room, err := newRoom("capacity", RoomOptions{Config: config, NewWorld: makeTestWorld,
		VisibleActor: func(receiver, other ActorState) bool { return receiver.Space == other.Space },
	})
	if err != nil {
		b.Fatal(err)
	}
	defer room.finish(nil)
	for index := 1; index <= config.MaxPlayers; index++ {
		joinTest(b, room, Connection(index), fmt.Sprintf("player-%d", index), nil)
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := room.advance(b.Context()); err != nil {
			b.Fatal(err)
		}
	}
}
