package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/netcode"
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

func TestPostgresJoinOrCreateBatchesFullRoomsAndReusesExpiredSeat(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var admissions atomic.Int64
	config := netcode.DefaultRoomConfig()
	config.MaxPlayers = 1
	mode := Mode{Key: "join-scale", Labels: []string{"phase", "zone"}, Options: netcode.RoomOptions{
		Config: config, NewWorld: func([]byte) (netcode.World, error) { return idleWorld{}, nil },
	}, AdmissionData: func(Character) ([]byte, error) {
		admissions.Add(1)
		return []byte(`{}`), nil
	}}
	first, second, _, worker := roomTestHostsWithWorker(t, ctx, store, mode)
	go func() { _ = first.network.Run(ctx) }()
	owner, _ := roomTestPlayer(t, ctx, store)
	_, member := roomTestPlayer(t, ctx, store)
	filter := JoinRoomFilter{Mode: mode.Key, Labels: map[string]string{"phase": rand.Text(), "zone": "west"}}

	rooms := make([]string, 0, 3)
	for range 3 {
		room, err := second.create(ctx, owner.ID, CreateRoom{Name: "Full room", Mode: mode.Key, Labels: filter.Labels}, "", false)
		if err != nil {
			t.Fatal(err)
		}
		rooms = append(rooms, room.ID)
	}
	slices.Sort(rooms)
	expiring := rooms[len(rooms)-1]
	seconds := 1
	if _, err := second.UpdateAdmission(ctx, expiring, owner.ID, false, RoomAdmissionUpdate{ReservationSeconds: &seconds}); err != nil {
		t.Fatal(err)
	}
	for _, id := range rooms {
		_, filler := roomTestPlayer(t, ctx, store)
		if _, err := second.Reserve(ctx, id, []Character{filler}); err != nil {
			t.Fatal(err)
		}
		view, err := second.publishOccupancy(ctx, id)
		if err != nil || view.Reserved != 1 || view.Capacity != 1 {
			t.Fatalf("publish full directory view: %+v, %v", view, err)
		}
	}
	for {
		view, err := second.Get(expiring)
		if err != nil {
			t.Fatal(err)
		}
		if view.Reserved == 0 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("the authoritative reservation did not expire")
		case <-time.After(20 * time.Millisecond):
		}
	}
	published, err := first.directory.room(ctx, expiring)
	if err != nil || published.Reserved != published.Capacity {
		t.Fatalf("fixture did not retain a stale full directory view: %+v, %v", published, err)
	}
	roomTestRequest(t, ctx, worker, http.MethodPost, roomJoinCandidatePath, owner.AccessToken, `{}`, http.StatusForbidden, nil)

	transport := first.directory.client.Transport
	calls, targetedCalls := 0, 0
	first.directory.client.Transport = roomJoinRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch {
		case request.URL.Path == roomJoinCandidatePath:
			calls++
		case strings.HasSuffix(request.URL.Path, "/reservations"):
			targetedCalls++
		}
		return transport.RoundTrip(request)
	})
	admissions.Store(0)
	grant, err := first.JoinOrCreate(ctx, member, filter, "Should reuse")
	if err != nil || grant.Room.ID != expiring || grant.Room.Node.ID != second.node.ID {
		t.Fatalf("join failed to reuse the expired seat: %+v, %v", grant, err)
	}
	if calls != 1 || targetedCalls != 0 || admissions.Load() != 1 {
		t.Fatalf("join probed full rooms individually: candidate calls=%d, targeted calls=%d, admissions=%d",
			calls, targetedCalls, admissions.Load())
	}
	publishedRooms, err := first.directory.search(ctx, "", roomQuery{mode: mode.Key, labels: filter.Labels, limit: 32})
	if err != nil || len(publishedRooms) != len(rooms) {
		t.Fatalf("stale occupancy led to a new room: %+v, %v", publishedRooms, err)
	}
}

func TestPostgresJoinOrCreateRecoversLostCandidateReply(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	first, second, _ := roomTestHosts(t, ctx, store)
	go func() { _ = first.network.Run(ctx) }()
	owner, _ := roomTestPlayer(t, ctx, store)
	_, member := roomTestPlayer(t, ctx, store)
	filter := JoinRoomFilter{Mode: "listing", Labels: map[string]string{"phase": rand.Text()}}
	room, err := second.create(ctx, owner.ID, CreateRoom{Name: "Remote", Mode: filter.Mode, Labels: filter.Labels}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	// The selected host still owns another eligible room after this listing becomes private.
	changes, err := second.create(ctx, owner.ID, CreateRoom{Name: "Listing edit", Mode: filter.Mode, Labels: filter.Labels}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if changes.ID > room.ID {
		room, changes = changes, room // Edit the locally preferred room before it is admitted.
	}
	transport := first.directory.client.Transport
	var lost JoinGrant
	first.directory.client.Transport = roomJoinRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path != roomJoinCandidatePath {
			return transport.RoundTrip(request)
		}
		private := true
		if _, err := second.UpdateListing(ctx, changes.ID, owner.ID, false, RoomListingUpdate{Unlisted: &private}); err != nil {
			return nil, err
		}
		response, err := transport.RoundTrip(request)
		if err != nil || response.StatusCode != http.StatusOK {
			return response, err
		}
		defer response.Body.Close()
		if err := json.NewDecoder(response.Body).Decode(&lost); err != nil {
			return nil, err
		}
		return nil, io.ErrUnexpectedEOF // The authoritative grant already exists.
	})
	if _, err := first.JoinOrCreate(ctx, member, filter, "Lost candidate response"); !errors.Is(err, errHostUnavailable) ||
		lost.Room.ID != room.ID || lost.Ticket == "" {
		t.Fatalf("ambiguous candidate reply did not stop join after the eligible room reserved: %+v, %v", lost, err)
	}
	views, err := first.directory.search(ctx, "", roomQuery{mode: filter.Mode, labels: filter.Labels, limit: 32})
	if err != nil || len(views) != 1 || views[0].ID != room.ID {
		t.Fatalf("lost candidate response created a duplicate public room: %+v, %v", views, err)
	}
	retry, err := first.JoinOrCreate(ctx, member, filter, "Retry reserved seat")
	if err != nil || retry.Ticket != lost.Ticket || !retry.ExpiresAt.Equal(lost.ExpiresAt) {
		t.Fatalf("retry did not recover the same committed ticket: %+v, %v", retry, err)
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
