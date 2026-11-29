package duel

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	roomhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/rooms"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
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

type duelSeats struct {
	mu      sync.Mutex
	invites map[string]admission.Grant
	room    *netcode.Room
}

func (s *duelSeats) Reserve(_ context.Context, user identity.Identity, room, player string) (admission.Grant, error) {
	if player != user.ID || room != "duel" {
		return admission.Grant{}, identity.ErrForbidden
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	grant := admission.Grant{Room: directory.RoomView{ID: room, Capacity: 2}, Character: player,
		Ticket: rand.Text(), ExpiresAt: time.Now().Add(time.Minute)}
	s.invites[player] = grant
	return grant, nil
}

func (s *duelSeats) admit(room string, ticket []byte) (netcode.Admission, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for player, grant := range s.invites {
		if string(ticket) == grant.Ticket && room == grant.Room.ID && time.Now().Before(grant.ExpiresAt) {
			delete(s.invites, player)
			return netcode.Admission{Principal: player}, nil
		}
	}
	return netcode.Admission{}, netcode.ErrInvalidAdmission
}

func (s *duelSeats) Leave(ctx context.Context, user identity.Identity, room, player string) error {
	if player != user.ID || room != "duel" {
		return identity.ErrForbidden
	}
	s.mu.Lock()
	delete(s.invites, player)
	s.mu.Unlock()
	return s.room.Leave(ctx, player)
}

func TestTwoPlayerDuelWithIndependentWorldAndAdmission(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	transport := &memoryTransport{incoming: make(chan netcode.TransportEvent, 16), outgoing: make(chan netcode.TransportEvent, 128)}
	seats := &duelSeats{invites: make(map[string]admission.Grant)}
	server, err := netcode.NewServer(transport, netcode.DefaultServerConfig(seats.admit))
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
	seats.room = room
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

	auth := map[string]string{rand.Text(): "left-player", rand.Text(): "right-player"}
	mux := http.NewServeMux()
	player := func(pattern string, handle httpapi.AccountEndpoint) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			user, err := httpapi.AuthenticateBearer(r, func(_ context.Context, token string) (identity.Identity, error) {
				account := auth[token]
				if account == "" {
					return identity.Identity{}, identity.ErrUnauthorized
				}
				return identity.Identity{Account: identity.Account{ID: account}}, nil
			})
			if err != nil {
				http.Error(w, err.Error(), http.StatusUnauthorized)
				return
			}
			if err := handle(w, r, user); err != nil {
				status := http.StatusBadRequest
				if errors.Is(err, identity.ErrForbidden) {
					status = http.StatusForbidden
				}
				http.Error(w, err.Error(), status)
			}
		})
	}
	if err := roomhttp.RegisterSeats(player, seats, nil); err != nil {
		t.Fatal(err)
	}
	request := func(method, path, token, body string, expected int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, r)
		if response.Code != expected {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, response.Code, expected, response.Body)
		}
		return response
	}
	const reservations = "/v1/rooms/duel/reservations"
	request(http.MethodPost, reservations, "unknown", `{"character_id":"left-player"}`, http.StatusUnauthorized)
	request(http.MethodPost, "/v1/matchmaking", "", "{}", http.StatusNotFound)
	request(http.MethodGet, "/v1/modes", "", "", http.StatusNotFound)
	tickets := map[string]string{}
	for token, owner := range auth {
		request(http.MethodPost, reservations, token, `{"character_id":"someone-else"}`, http.StatusForbidden)
		body, err := json.Marshal(map[string]string{"character_id": owner})
		if err != nil {
			t.Fatal(err)
		}
		response := request(http.MethodPost, reservations, token, string(body), http.StatusCreated)
		var grant admission.Grant
		if err := json.Unmarshal(response.Body.Bytes(), &grant); err != nil || grant.Ticket == "" || grant.Character != owner {
			t.Fatalf("reservation: %+v, %v", grant, err)
		}
		tickets[owner] = grant.Ticket
	}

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
	a, b := connect(1, tickets["left-player"]), connect(2, tickets["right-player"])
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
