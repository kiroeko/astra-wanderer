package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPostgresJoinOrCreateConvergesAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	first, second, entry, worker := roomTestHostsWithWorker(t, ctx, store)
	go func() { _ = first.network.Run(ctx) }()

	type player struct {
		session   Session
		character Character
	}
	players := make([]player, 8)
	for index := range players {
		session, character := roomTestPlayer(t, ctx, store)
		players[index] = player{session, character}
	}
	phase := rand.Text()
	filter := JoinRoomFilter{Mode: "listing", Labels: map[string]string{"phase": phase, "zone": "west"}}
	hidden, err := second.create(ctx, players[0].session.ID, CreateRoom{
		Name: "Hidden", Mode: filter.Mode, Labels: filter.Labels, Unlisted: true,
	}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	locked, err := second.create(ctx, players[0].session.ID, CreateRoom{
		Name: "Locked", Mode: filter.Mode, Labels: filter.Labels,
	}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	if _, err := second.UpdateAdmission(ctx, locked.ID, players[0].session.ID, false, RoomAdmissionUpdate{Accepting: &closed}); err != nil {
		t.Fatal(err)
	}

	request := func(server *httptest.Server, participant player, labels map[string]string, want int) JoinGrant {
		t.Helper()
		body, err := json.Marshal(map[string]any{"mode": filter.Mode, "labels": labels, "character_id": participant.character.ID})
		if err != nil {
			t.Fatal(err)
		}
		var grant JoinGrant
		var output any
		if want == http.StatusCreated {
			output = &grant
		}
		roomTestRequest(t, ctx, server, http.MethodPost, "/v1/rooms/join-or-create",
			participant.session.AccessToken, string(body), want, output)
		return grant
	}

	const concurrent = 6
	granted := make([]JoinGrant, concurrent)
	start := make(chan struct{})
	var running sync.WaitGroup
	for index := range concurrent {
		server := entry
		if index%2 != 0 {
			server = worker
		}
		running.Add(1)
		go func() {
			defer running.Done()
			<-start
			granted[index] = request(server, players[index], filter.Labels, http.StatusCreated)
		}()
	}
	close(start)
	running.Wait()
	target := granted[0].Room
	if target.ID == "" || target.ID == hidden.ID || target.ID == locked.ID || !filter.matches(target) {
		t.Fatalf("join-or-create used an ineligible room: %+v", target)
	}
	for index, grant := range granted {
		if grant.Room.ID != target.ID || grant.Character != players[index].character.ID {
			t.Fatalf("same filters allocated different rooms: %+v", granted)
		}
	}
	fresh, err := first.directory.search(ctx, "", roomQuery{mode: filter.Mode, labels: filter.Labels, limit: 32})
	if err != nil || len(fresh) != 2 {
		t.Fatalf("search should see exactly the original locked room and one new public room: %v %v", fresh, err)
	}
	retry := request(worker, players[0], filter.Labels, http.StatusCreated)
	if retry.Ticket != granted[0].Ticket || !retry.ExpiresAt.Equal(granted[0].ExpiresAt) {
		t.Fatalf("retry after crossing the entry host replaced the reservation: %+v", retry)
	}
	request(entry, players[0], map[string]string{"phase": "different"}, http.StatusConflict)
	request(worker, players[6], map[string]string{"undeclared": "value"}, http.StatusBadRequest)

	owner := first
	if target.Node.ID == second.node.ID {
		owner = second
	}
	limit := concurrent
	if _, err := owner.UpdateAdmission(ctx, target.ID, target.Owner, false, RoomAdmissionUpdate{Capacity: &limit}); err != nil {
		t.Fatal(err)
	}
	next := request(entry, players[6], filter.Labels, http.StatusCreated)
	if next.Room.ID == "" || next.Room.ID == target.ID || next.Room.ID == locked.ID || next.Room.ID == hidden.ID {
		t.Fatalf("full room did not lead to another eligible allocation: %+v", next)
	}
	different := map[string]string{"phase": phase, "zone": "east"}
	split := request(worker, players[7], different, http.StatusCreated)
	if split.Room.ID == target.ID || split.Room.ID == next.Room.ID || !matchesLabels(split.Room.Labels, different) {
		t.Fatalf("a different label group entered the wrong room: %+v", split)
	}
}

func TestPostgresJoinOrCreateFencesLateRemoteCreate(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	first, second, _ := roomTestHosts(t, ctx, store)
	go func() { _ = first.network.Run(ctx) }()
	session, character := roomTestPlayer(t, ctx, store)
	if _, err := first.create(ctx, session.ID, CreateRoom{Name: "Loading host", Mode: "listing"}, "", false); err != nil {
		t.Fatal(err)
	}

	filter := JoinRoomFilter{Mode: "listing", Labels: map[string]string{"phase": rand.Text()}}
	// A coordinator that crashed no longer controls an expired claim.
	if _, err := store.db.ExecContext(ctx, `INSERT INTO room_join_claims (filter_key, token, expires_at)
		VALUES ($1, $2, clock_timestamp() - INTERVAL '1 second')`, filter.key(), rand.Text()); err != nil {
		t.Fatal(err)
	}
	transport := first.directory.client.Transport
	var lost atomic.Bool
	first.directory.client.Transport = roomJoinRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		response, err := transport.RoundTrip(request)
		if err == nil && request.Method == http.MethodPost && request.URL.Path == "/internal/v1/rooms" &&
			response.StatusCode == http.StatusOK && lost.CompareAndSwap(false, true) {
			// The room is already durable when the response disappears.
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			return nil, io.ErrUnexpectedEOF
		}
		return response, err
	})
	grant, err := first.JoinOrCreate(ctx, character, filter, "Lost reply fixture")
	if err != nil || !lost.Load() || grant.Room.Node.ID != second.node.ID {
		t.Fatalf("remote-create reply loss did not recover the committed room: %+v %v", grant, err)
	}
	rooms, err := first.directory.search(ctx, "", roomQuery{mode: filter.Mode, labels: filter.Labels, limit: 32})
	if err != nil || len(rooms) != 1 || rooms[0].ID != grant.Room.ID {
		t.Fatalf("remote reply loss produced a duplicate allocation: %v %v", rooms, err)
	}

	lateToken := rand.Text()
	_, err = first.directory.withJoinClaim(ctx, filter.key(), lateToken, func() (JoinGrant, error) {
		return JoinGrant{}, context.Canceled
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("did not establish then release the canceled coordinator claim: %v", err)
	}
	_, err = hostCall[RoomView](ctx, first.directory, second.node, http.MethodPost, "/internal/v1/rooms", remoteRoomAllocation{
		Owner: session.ID, RequestID: lateToken, JoinFilterKey: filter.key(),
		Request: CreateRoom{Name: "Late request", Mode: filter.Mode, Labels: filter.Labels},
	})
	if !errors.Is(err, errHostUnavailable) {
		t.Fatalf("released coordinator published a late duplicate room: %v", err)
	}
	rooms, err = first.directory.search(ctx, "", roomQuery{mode: filter.Mode, labels: filter.Labels, limit: 32})
	if err != nil || len(rooms) != 1 {
		t.Fatalf("late remote creation changed the durable room directory: %v %v", rooms, err)
	}
}

type roomJoinRoundTripFunc func(*http.Request) (*http.Response, error)

func (f roomJoinRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func roomTestPlayer(t *testing.T, ctx context.Context, store *Store) (Session, Character) {
	t.Helper()
	session := roomTestSession(t, ctx, store, Player, "game")
	character, err := store.CreateCharacter(ctx, session.ID, "Join fixture", "fixture", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	return session, character
}
