package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/wire"
	"google.golang.org/protobuf/proto"
)

func TestPostgresLateMatchRoomAllocation(t *testing.T) {
	for _, fixture := range []struct {
		name          string
		publishBefore bool
	}{
		{name: "commit before timeout", publishBefore: true},
		{name: "late delivery after fallback"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			store := testPostgresStore(t)
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			key := rand.Text() + rand.Text()
			mode := useMatchPolicy(rand.Text(), MatchPolicy{})
			mode.Options.NewWorld = func([]byte) (netcode.World, error) { return lateRoomWorld{}, nil }
			entryRooms, entry, fallbackWire := lateRoomTestHost(t, ctx, store, key, mode, "east", nil)

			type delayedCreate struct {
				request   remoteRoomAllocation
				published RoomView
				err       error
			}
			intercepted := make(chan delayedCreate, 1)
			var firstCreate atomic.Bool
			wrap := func(api *API) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodPost || r.URL.Path != "/internal/v1/rooms" || !firstCreate.CompareAndSwap(false, true) {
						api.ServeHTTP(w, r)
						return
					}
					var outcome delayedCreate
					body, err := io.ReadAll(r.Body)
					if err == nil {
						err = json.Unmarshal(body, &outcome.request)
					}
					if err == nil && fixture.publishBefore {
						r.Body = io.NopCloser(bytes.NewReader(body))
						response := httptest.NewRecorder()
						api.ServeHTTP(response, r)
						if response.Code != http.StatusOK {
							err = fmt.Errorf("worker returned %d: %s", response.Code, response.Body.String())
						} else {
							err = json.Unmarshal(response.Body.Bytes(), &outcome.published)
						}
					}
					outcome.err = err
					intercepted <- outcome
					// No response headers reach the matcher. The underlying HTTP
					// request must be canceled by its per-host deadline.
					select {
					case <-r.Context().Done():
					case <-ctx.Done():
					}
				})
			}
			workerRooms, worker, workerWire := lateRoomTestHost(t, ctx, store, key, mode, "west", wrap)

			first, firstCharacter := roomTestPlayer(t, ctx, store)
			second, secondCharacter := roomTestPlayer(t, ctx, store)
			left := MatchRequest{Mode: mode.Key, Region: "west", CharacterID: firstCharacter.ID}
			right := MatchRequest{Mode: mode.Key, Region: "west", CharacterID: secondCharacter.ID}
			firstStatus := submitMatchPolicy(t, ctx, entry, first, left)
			if firstStatus.State != "queued" {
				t.Fatalf("first player was not queued: %+v", firstStatus)
			}
			// Form the batch via the player route, with no placement candidate
			// until the bounded background assignment below.
			if _, err := store.db.ExecContext(ctx, "UPDATE room_hosts SET accepts_rooms = FALSE WHERE id IN ($1, $2)",
				entryRooms.node.ID, workerRooms.node.ID); err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(right)
			if err != nil {
				t.Fatal(err)
			}
			roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/matchmaking", second.AccessToken,
				string(body), http.StatusConflict, nil)
			beforeLeft := loadMatchPolicyTicket(t, ctx, entry, first)
			beforeRight := loadMatchPolicyTicket(t, ctx, entry, second)
			if beforeLeft.ID != firstStatus.ID || beforeLeft.Batch == "" || beforeRight.Batch != beforeLeft.Batch ||
				beforeLeft.State != "allocating" || beforeRight.State != "allocating" {
				t.Fatalf("pending players do not share one durable batch: %+v %+v", beforeLeft, beforeRight)
			}
			if _, err := store.db.ExecContext(ctx, "UPDATE room_hosts SET accepts_rooms = TRUE WHERE id IN ($1, $2)",
				entryRooms.node.ID, workerRooms.node.ID); err != nil {
				t.Fatal(err)
			}
			flushMatchRetry(t, ctx, store, beforeLeft.Batch)

			tick, stopTick := context.WithTimeout(ctx, time.Second)
			err = entry.Config.Handler.(*API).matcher.Tick(tick)
			stopTick()
			if err != nil {
				t.Fatalf("one silent host consumed the entire assignment: %v", err)
			}
			var delayed delayedCreate
			select {
			case delayed = <-intercepted:
			case <-ctx.Done():
				t.Fatal("matcher did not first try the preferred worker")
			}
			if delayed.err != nil || delayed.request.Owner != first.ID ||
				delayed.request.RequestID != "match-"+beforeLeft.Batch || !delayed.request.Match {
				t.Fatalf("did not intercept the original durable batch allocation: %+v", delayed)
			}

			wantHost, wantWire := entryRooms, fallbackWire
			if fixture.publishBefore {
				wantHost, wantWire = workerRooms, workerWire
			}
			got := make([]MatchStatus, 2)
			for i, player := range []Session{first, second} {
				roomTestRequest(t, ctx, worker, http.MethodGet, "/v1/matchmaking/current",
					player.AccessToken, "", http.StatusOK, &got[i])
				saved := loadMatchPolicyTicket(t, ctx, entry, player)
				if saved.Batch != beforeLeft.Batch || got[i].State != "matched" || got[i].Grant == nil ||
					got[i].Grant.Room.Node.ID != wantHost.node.ID {
					t.Fatalf("match %d did not recover a grant on %s: %+v", i, wantHost.node.ID, got[i])
				}
			}
			room := got[0].Grant.Room
			if got[0].ID != beforeLeft.ID || got[1].ID != beforeRight.ID ||
				got[1].Grant.Room.ID != room.ID || got[0].Grant.Ticket == got[1].Grant.Ticket ||
				fixture.publishBefore && delayed.published.ID != room.ID {
				t.Fatalf("room recovery changed the batch or its authoritative room: %+v", got)
			}

			// A late delivery over actual host HTTP reads the winning room
			// even when it arrives on a different host than the winner.
			late, err := hostCall[RoomView](ctx, entryRooms.directory, workerRooms.node,
				http.MethodPost, "/internal/v1/rooms", delayed.request)
			if err != nil || late.ID != room.ID || late.Node.ID != wantHost.node.ID {
				t.Fatalf("late delivery allocated against another authority: %+v %v", late, err)
			}
			var count int
			if err := store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM hosted_rooms WHERE mode_key = $1", mode.Key).Scan(&count); err != nil || count != 1 {
				t.Fatalf("late delivery published %d rooms: %v", count, err)
			}
			for i, player := range []Session{first, second} {
				request := left
				if i == 1 {
					request = right
				}
				retry := submitMatchPolicy(t, ctx, worker, player, request)
				if retry.ID != got[i].ID || retry.Grant == nil || retry.Grant.Room.ID != room.ID ||
					retry.Grant.Ticket != got[i].Grant.Ticket || !retry.Grant.ExpiresAt.Equal(got[i].Grant.ExpiresAt) {
					t.Fatalf("retry replaced the original grant for player %d: %+v", i, retry)
				}
				wantWire.join(t, ctx, netcode.Connection(i+1), *retry.Grant)
			}
		})
	}
}

func lateRoomTestHost(t *testing.T, ctx context.Context, store *Store, key string, mode Mode, region string,
	wrap func(*API) http.Handler,
) (*Rooms, *httptest.Server, *lateRoomWire) {
	t.Helper()
	httpServer := httptest.NewUnstartedServer(nil)
	t.Cleanup(httpServer.Close)
	wireTransport := newLateRoomWire()
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true
	network, err := netcode.NewServer(wireTransport, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = network.Close() })
	rooms, err := NewRooms(network, Node{ID: rand.Text(), API: "http://" + httpServer.Listener.Addr().String(),
		UDP: "127.0.0.1:7000"}, []Mode{mode})
	if err != nil {
		t.Fatal(err)
	}
	if err := rooms.EnableCluster(ctx, store, key, HostClusterOptions{
		Placement: HostPlacementConfig{Region: region},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rooms.ReleaseHost(context.Background()) })
	api, err := NewAPI(store, rooms, APIOptions{Templates: []CharacterTemplate{
		{Key: "fixture", Name: "Fixture", Initial: json.RawMessage(`{}`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	httpServer.Config.Handler = api
	if wrap != nil {
		httpServer.Config.Handler = wrap(api)
	}
	httpServer.Start()
	go func() { _ = network.Run(ctx) }()
	return rooms, httpServer, wireTransport
}

type lateRoomWorld struct{ idleWorld }

func (lateRoomWorld) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	actors := make([]netcode.ActorState, len(input.Players))
	for i, player := range input.Players {
		actors[i] = netcode.ActorState{ID: player.Actor}
	}
	return netcode.Frame{Actors: actors}, nil
}

type lateRoomWireReply struct {
	connection netcode.Connection
	packet     *wire.Packet
}

type lateRoomWire struct {
	idleTransport
	input  chan netcode.TransportEvent
	output chan lateRoomWireReply
}

func newLateRoomWire() *lateRoomWire {
	return &lateRoomWire{input: make(chan netcode.TransportEvent, 4), output: make(chan lateRoomWireReply, 4)}
}

func (transport *lateRoomWire) Read() (netcode.TransportEvent, bool, error) {
	select {
	case event := <-transport.input:
		return event, true, nil
	default:
		return netcode.TransportEvent{}, false, nil
	}
}

func (transport *lateRoomWire) Send(connection netcode.Connection, data []byte, delivery netcode.Delivery) (bool, error) {
	if delivery == netcode.Reliable {
		packet := new(wire.Packet)
		if err := proto.Unmarshal(data, packet); err != nil {
			return false, err
		}
		if packet.GetWelcome() != nil || packet.GetFailure() != nil {
			transport.output <- lateRoomWireReply{connection, packet}
		}
	}
	return true, nil
}

func (transport *lateRoomWire) join(t *testing.T, ctx context.Context, connection netcode.Connection, grant JoinGrant) {
	t.Helper()
	ticket, err := base64.RawURLEncoding.DecodeString(grant.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := proto.Marshal(&wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
		Version: netcode.ProtocolVersion, Room: grant.Room.ID, Ticket: ticket,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	transport.input <- netcode.TransportEvent{Connection: connection, Kind: netcode.Connected}
	transport.input <- netcode.TransportEvent{Connection: connection, Kind: netcode.Message, Data: payload}
	select {
	case reply := <-transport.output:
		if reply.connection != connection || reply.packet.GetWelcome() == nil {
			t.Fatalf("player grant was not accepted by authoritative room: %v", reply.packet)
		}
	case <-ctx.Done():
		t.Fatal("authoritative room did not answer the join")
	}
}
