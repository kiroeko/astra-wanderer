package duel

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

const strikeKind = 1

type duelWorld struct {
	startingHealth byte
	health         map[netcode.ActorID]byte
}

func newDuel(initial []byte) (netcode.World, error) {
	if len(initial) != 1 || initial[0] == 0 {
		return nil, errors.New("duel requires positive starting health")
	}
	return &duelWorld{startingHealth: initial[0], health: make(map[netcode.ActorID]byte)}, nil
}

func (*duelWorld) TickRate() uint32                     { return 60 }
func (*duelWorld) Close() error                         { return nil }
func (*duelWorld) InitialFrame() (netcode.Frame, error) { return netcode.Frame{}, nil }

func (w *duelWorld) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	for _, seat := range input.Seats {
		if seat.Join {
			w.health[seat.Actor] = w.startingHealth
		} else {
			delete(w.health, seat.Actor)
		}
	}
	frame := netcode.Frame{CommandApplied: make([]bool, len(input.Commands)), CommandResponses: make([][]byte, len(input.Commands))}
	for i, command := range input.Commands {
		if len(w.health) != 2 || w.health[command.Actor] == 0 || command.Kind != strikeKind {
			continue
		}
		for target, health := range w.health {
			if target == command.Actor || health == 0 {
				continue
			}
			w.health[target] = health - 1
			frame.CommandApplied[i] = true
			frame.CommandResponses[i] = []byte{health - 1}
		}
	}
	for id, health := range w.health {
		frame.Actors = append(frame.Actors, netcode.ActorState{ID: id, Data: []byte{health}})
	}
	slices.SortFunc(frame.Actors, func(a, b netcode.ActorState) int { return cmp.Compare(a.ID, b.ID) })
	return frame, nil
}

type memoryTransport struct {
	incoming chan netcode.TransportEvent
	outgoing chan netcode.TransportEvent
}

func (*memoryTransport) Pump() error                         { return nil }
func (*memoryTransport) Disconnect(netcode.Connection, bool) {}
func (*memoryTransport) Close() error                        { return nil }

func (m *memoryTransport) Read() (netcode.TransportEvent, bool, error) {
	select {
	case event := <-m.incoming:
		return event, true, nil
	default:
		return netcode.TransportEvent{}, false, nil
	}
}

func (m *memoryTransport) Send(connection netcode.Connection, data []byte, _ netcode.Delivery) (bool, error) {
	select {
	case m.outgoing <- netcode.TransportEvent{Connection: connection, Data: slices.Clone(data)}:
		return true, nil
	default:
		return false, nil
	}
}

func TestTwoPlayerDuelWithIndependentWorldAndAdmission(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	transport := &memoryTransport{incoming: make(chan netcode.TransportEvent, 16), outgoing: make(chan netcode.TransportEvent, 128)}
	left, right := rand.Text(), rand.Text()
	invites := map[string]string{left: "left-player", right: "right-player"}
	server, err := netcode.NewServer(transport, netcode.DefaultServerConfig(func(room string, ticket []byte) (netcode.Admission, error) {
		principal := invites[string(ticket)]
		if room != "duel" || principal == "" {
			return netcode.Admission{}, netcode.ErrInvalidAdmission
		}
		return netcode.Admission{Principal: principal}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	config := netcode.DefaultRoomConfig()
	config.MaxPlayers, config.MaxActors = 2, 2
	room, err := server.AddRoom("duel", netcode.RoomOptions{Config: config, Initial: []byte{2}, NewWorld: newDuel,
		Actions: []netcode.ActionRegistration{{Kind: strikeKind, Name: "strike", PayloadBytes: []int{0}}}})
	if err != nil {
		server.Close()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil || room.Err() != nil {
				t.Errorf("duel shutdown: server=%v room=%v", err, room.Err())
			}
		case <-time.After(2 * time.Second):
			t.Error("duel server did not exit")
		}
	})

	send := func(id netcode.Connection, packet *wire.Packet) {
		t.Helper()
		data, err := proto.Marshal(packet)
		if err != nil {
			t.Fatal(err)
		}
		transport.incoming <- netcode.TransportEvent{Kind: netcode.Message, Connection: id, Data: data}
	}
	await := func(id netcode.Connection, accept func(*wire.Packet) bool) *wire.Packet {
		t.Helper()
		for {
			select {
			case event := <-transport.outgoing:
				var packet wire.Packet
				if err := proto.Unmarshal(event.Data, &packet); err != nil {
					t.Fatal(err)
				}
				if event.Connection == id && accept(&packet) {
					return &packet
				}
			case <-ctx.Done():
				t.Fatalf("duel peer %d did not receive its packet: %v", id, ctx.Err())
			}
		}
	}
	join := func(id netcode.Connection, ticket string) {
		transport.incoming <- netcode.TransportEvent{Kind: netcode.Connected, Connection: id}
		send(id, &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{Version: netcode.ProtocolVersion, Room: "duel", Ticket: []byte(ticket)}}})
	}
	connect := func(id netcode.Connection, ticket string) *wire.Welcome {
		t.Helper()
		join(id, ticket)
		welcome := await(id, func(p *wire.Packet) bool { return p.GetWelcome() != nil }).GetWelcome()
		baseline := welcome.GetBaseline()
		send(id, &wire.Packet{Body: &wire.Packet_WelcomeAck{WelcomeAck: &wire.WelcomeAck{Epoch: baseline.GetEpoch(), BaselineTick: baseline.GetTick()}}})
		return welcome
	}
	join(3, "unknown-invite")
	denied := await(3, func(p *wire.Packet) bool { return p.GetFailure() != nil }).GetFailure()
	if denied.Code != wire.FailureCode_FAILURE_CODE_UNAUTHORIZED {
		t.Fatalf("unknown invite: %v", denied)
	}
	a, b := connect(1, left), connect(2, right)
	if a.ActorId == b.ActorId || len(room.Members()) != 2 {
		t.Fatalf("the two invitations did not produce distinct seats: %+v", room.Members())
	}
	strike := func(id netcode.Connection, welcome *wire.Welcome, seq uint64) *wire.ActionResult {
		t.Helper()
		tick, _ := room.State()
		send(id, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{Epoch: welcome.Baseline.Epoch,
			Sequence: seq, Kind: strikeKind, IssuedTick: uint64(tick + 1)}}})
		return await(id, func(p *wire.Packet) bool { return p.GetResult().GetSequence() == seq }).GetResult()
	}
	first := strike(1, a, 1)
	if first.Code != wire.ResultCode_RESULT_CODE_APPLIED || !slices.Equal(first.Payload, []byte{1}) {
		t.Fatalf("first strike: %v", first)
	}
	if retry := strike(1, a, 1); !proto.Equal(first, retry) {
		t.Fatalf("retry did not return the original strike: %v / %v", first, retry)
	}
	if last := strike(1, a, 2); last.Code != wire.ResultCode_RESULT_CODE_APPLIED || !slices.Equal(last.Payload, []byte{0}) {
		t.Fatalf("finishing strike: %v", last)
	}
	if counter := strike(2, b, 1); counter.Code != wire.ResultCode_RESULT_CODE_REJECTED {
		t.Fatalf("defeated seat could still strike: %v", counter)
	}
	await(2, func(p *wire.Packet) bool {
		return slices.ContainsFunc(p.GetSnapshot().GetActors(), func(actor *wire.Actor) bool {
			return actor.GetId() == b.ActorId && slices.Equal(actor.GetData(), []byte{0})
		})
	})
}
