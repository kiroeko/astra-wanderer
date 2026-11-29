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
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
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
				published roomdirectory.RoomView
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
			left := matchmaking.Request{Mode: mode.Key, Region: "west", CharacterID: firstCharacter.ID}
			right := matchmaking.Request{Mode: mode.Key, Region: "west", CharacterID: secondCharacter.ID}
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
			got := make([]matchmaking.Status, 2)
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
			late, err := hostCall[roomdirectory.RoomView](ctx, entryRooms.directory, workerRooms.node,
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

func TestPostgresConfirmedAutoRoomLostReservationResponse(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	key := rand.Text() + rand.Text()
	mode := useMatchPolicy(rand.Text(), MatchPolicy{ConfirmationTimeout: 30 * time.Second})
	mode.Options.NewWorld = func([]byte) (netcode.World, error) { return lateRoomWorld{}, nil }
	entryRooms, entry, _ := lateRoomTestHost(t, ctx, store, key, mode, "east", nil)
	workerRooms, worker, workerWire := lateRoomTestHost(t, ctx, store, key, mode, "west", nil)

	type droppedReservation struct {
		path   string
		grants []admission.Grant
		err    error
	}
	dropped := make(chan droppedReservation, 1)
	var reservations atomic.Int32
	transport := entryRooms.directory.client.Transport
	entryRooms.directory.client.Transport = roomJoinRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		response, err := transport.RoundTrip(request)
		if request.Method != http.MethodPost || !strings.HasPrefix(request.URL.Path, "/internal/v1/rooms/") ||
			!strings.HasSuffix(request.URL.Path, "/reservations") || reservations.Add(1) != 1 {
			return response, err
		}
		result := droppedReservation{path: request.URL.Path, err: err}
		if err == nil {
			defer response.Body.Close()
			if response.StatusCode != http.StatusOK {
				result.err = fmt.Errorf("worker reservation returned %s", response.Status)
			} else {
				result.err = json.NewDecoder(response.Body).Decode(&result.grants)
			}
		}
		dropped <- result
		if result.err != nil {
			return nil, result.err
		}
		// The real worker already committed both seats and returned their grants.
		return nil, io.ErrUnexpectedEOF
	})

	first, firstCharacter := roomTestPlayer(t, ctx, store)
	second, secondCharacter := roomTestPlayer(t, ctx, store)
	players := [2]Session{first, second}
	characters := [2]string{firstCharacter.ID, secondCharacter.ID}
	left := submitMatchPolicy(t, ctx, entry, first, matchmaking.Request{Mode: mode.Key, Region: "west", CharacterID: characters[0]})
	right := submitMatchPolicy(t, ctx, entry, second, matchmaking.Request{Mode: mode.Key, Region: "west", CharacterID: characters[1]})
	if left.State != "queued" || right.State != "confirming" || right.Confirmation == nil ||
		right.Confirmation.ID == "" || right.Confirmation.Players != len(players) {
		t.Fatalf("players did not form a confirmation batch: %+v %+v", left, right)
	}
	ticketIDs := [2]string{left.ID, right.ID}
	batch := right.Confirmation.ID
	vote := confirmMatch(t, ctx, entry, first, left.ID, batch, true, http.StatusOK)
	if vote.Confirmation == nil || !vote.Confirmation.Confirmed || vote.Grant != nil || reservations.Load() != 0 {
		t.Fatalf("first vote unexpectedly started placement: %+v", vote)
	}

	// The durable live revision is matchmaking's transaction-bound notification.
	revisions := func() [2]uint64 {
		t.Helper()
		var values [2]uint64
		for index, player := range players {
			if err := store.db.QueryRowContext(ctx, "SELECT revision FROM live_topics WHERE topic = $1",
				matchmaking.Topic(player.ID)).Scan(&values[index]); err != nil {
				t.Fatal(err)
			}
		}
		return values
	}
	before := revisions()
	pending := confirmMatch(t, ctx, entry, second, right.ID, batch, true, http.StatusOK)
	if pending.State != "queued" || pending.ID != right.ID || pending.Confirmation != nil || pending.Grant != nil {
		t.Fatalf("the coordinator published a placement without its reply: %+v", pending)
	}
	var lost droppedReservation
	select {
	case lost = <-dropped:
	default:
		t.Fatal("the coordinator did not attempt a remote reservation after the final vote")
	}
	if lost.err != nil || len(lost.grants) != len(players) {
		t.Fatalf("the remote commit was not observed before dropping its response: %+v", lost)
	}
	room := lost.grants[0].Room
	if room.ID == "" || room.Node.ID != workerRooms.node.ID || lost.path != "/internal/v1/rooms/"+room.ID+"/reservations" ||
		lost.grants[0].Ticket == lost.grants[1].Ticket {
		t.Fatalf("the remote request did not reserve distinct grants on its original room: %+v", lost.grants)
	}
	for index, player := range players {
		ticket := loadMatchPolicyTicket(t, ctx, entry, player)
		if ticket.ID != ticketIDs[index] || ticket.Batch != batch || ticket.State != "allocating" ||
			!ticket.Confirmation.Confirmed || len(ticket.Data.Grants) != 0 {
			t.Fatalf("original confirmed batch did not remain eligible for recovery: %+v", ticket)
		}
	}
	checkPlacement := func() {
		t.Helper()
		var rooms, original, seats, members int
		if err := store.db.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER
			(WHERE id = $2 AND request_id = $3 AND host_id = $4)
			FROM hosted_rooms WHERE mode_key = $1`, mode.Key, room.ID, "match-"+batch, workerRooms.node.ID).
			Scan(&rooms, &original); err != nil || rooms != 1 || original != 1 {
			t.Fatalf("confirmed batch owns %d rooms, %d with the original identity: %v", rooms, original, err)
		}
		if err := store.db.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE character_id IN ($2, $3))
			FROM hosted_seats WHERE room_id = $1`, room.ID, characters[0], characters[1]).
			Scan(&seats, &members); err != nil || seats != len(players) || members != len(players) {
			t.Fatalf("authoritative room has %d durable seats, %d for original characters: %v", seats, members, err)
		}
	}
	checkPlacement()
	afterVote := revisions()
	if afterVote != [2]uint64{before[0] + 1, before[1] + 1} {
		t.Fatalf("lost reply published more than the final confirmation vote: %v -> %v", before, afterVote)
	}

	flushMatchRetry(t, ctx, store, batch)
	matcher := entry.Config.Handler.(*API).matcher
	expectMatchTick(t, ctx, matcher, nil)
	if attempts := reservations.Load(); attempts != 2 {
		t.Fatalf("expected one renewed request to the original room owner, got %d reservation requests", attempts)
	}
	checkPlacement()
	assertGrant := func(index int, status matchmaking.Status) {
		t.Helper()
		want := lost.grants[index]
		got := status.Grant
		if status.ID != ticketIDs[index] || status.State != "matched" || got == nil ||
			got.Room.ID != room.ID || got.Room.Node.ID != workerRooms.node.ID || got.Character != characters[index] ||
			want.Character != characters[index] || want.Ticket == "" || got.Ticket != want.Ticket || !got.ExpiresAt.Equal(want.ExpiresAt) {
			t.Fatalf("recovery replaced player %d's grant: got %+v, want %+v", index, status, want)
		}
	}
	afterMatch := revisions()
	if afterMatch != [2]uint64{afterVote[0] + 1, afterVote[1] + 1} {
		t.Fatalf("recovery did not publish exactly one match notification per player: %v -> %v", afterVote, afterMatch)
	}
	for index, player := range players {
		assertGrant(index, matchConfirmationStatus(t, ctx, worker, player))
		ticket := loadMatchPolicyTicket(t, ctx, entry, player)
		if ticket.Batch != batch || !ticket.Confirmation.Confirmed {
			t.Fatalf("placement no longer belongs to the original confirmed batch: %+v", ticket)
		}
		assertGrant(index, confirmMatch(t, ctx, worker, player, ticketIDs[index], batch, true, http.StatusOK))
	}
	expectMatchTick(t, ctx, matcher, nil)
	if afterReplay := revisions(); afterReplay != afterMatch || reservations.Load() != 2 {
		t.Fatalf("replayed confirmation or scheduler tick wrote another placement or notification: %v -> %v", afterMatch, afterReplay)
	}
	for index, grant := range lost.grants {
		workerWire.join(t, ctx, netcode.Connection(index+1), grant)
	}
}

func lateRoomTestHost(t *testing.T, ctx context.Context, store *Store, key string, mode Mode, region string,
	wrap func(*API) http.Handler, linked ...Mode,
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
	rooms, err := NewRooms(network, roomdirectory.Node{ID: rand.Text(), API: "http://" + httpServer.Listener.Addr().String(),
		UDP: "127.0.0.1:7000"}, append([]Mode{mode}, linked...))
	if err != nil {
		t.Fatal(err)
	}
	if err := publishTestCluster(ctx, rooms, store, key, HostClusterOptions{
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

func (transport *lateRoomWire) join(t *testing.T, ctx context.Context, connection netcode.Connection, grant admission.Grant) {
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
