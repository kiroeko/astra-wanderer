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

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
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
	hidden, err := second.create(ctx, players[0].session.ID, roomdirectory.CreateRoom{
		Name: "Hidden", Mode: filter.Mode, Labels: filter.Labels, Unlisted: true,
	}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	locked, err := second.create(ctx, players[0].session.ID, roomdirectory.CreateRoom{
		Name: "Locked", Mode: filter.Mode, Labels: filter.Labels,
	}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	if _, err := second.UpdateAdmission(ctx, locked.ID, players[0].session.ID, false, RoomAdmissionUpdate{Accepting: &closed}); err != nil {
		t.Fatal(err)
	}

	request := func(server *httptest.Server, participant player, labels map[string]string, want int) admission.Grant {
		t.Helper()
		body, err := json.Marshal(map[string]any{"mode": filter.Mode, "labels": labels, "character_id": participant.character.ID})
		if err != nil {
			t.Fatal(err)
		}
		var grant admission.Grant
		var output any
		if want == http.StatusCreated {
			output = &grant
		}
		roomTestRequest(t, ctx, server, http.MethodPost, "/v1/rooms/join-or-create",
			participant.session.AccessToken, string(body), want, output)
		return grant
	}

	const concurrent = 6
	granted := make([]admission.Grant, concurrent)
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
	if target.ID == "" || target.ID == hidden.ID || target.ID == locked.ID || !filter.Matches(target) {
		t.Fatalf("join-or-create used an ineligible room: %+v", target)
	}
	for index, grant := range granted {
		if grant.Room.ID != target.ID || grant.Character != players[index].character.ID {
			t.Fatalf("same filters allocated different rooms: %+v", granted)
		}
	}
	fresh, err := first.directory.projection().Search(ctx, "", roomdirectory.SearchQuery{Mode: filter.Mode, Labels: filter.Labels, Limit: 32})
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
	if split.Room.ID == target.ID || split.Room.ID == next.Room.ID || !roomdirectory.MatchesLabels(split.Room.Labels, different) {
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
	if _, err := first.create(ctx, session.ID, roomdirectory.CreateRoom{Name: "Loading host", Mode: "listing"}, "", false); err != nil {
		t.Fatal(err)
	}

	filter := JoinRoomFilter{Mode: "listing", Labels: map[string]string{"phase": rand.Text()}}
	// A coordinator that crashed no longer controls an expired claim.
	if _, err := store.db.ExecContext(ctx, `INSERT INTO room_join_claims (filter_key, token, expires_at)
		VALUES ($1, $2, clock_timestamp() - INTERVAL '1 second')`, filter.Key(), rand.Text()); err != nil {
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
	rooms, err := first.directory.projection().Search(ctx, "", roomdirectory.SearchQuery{Mode: filter.Mode, Labels: filter.Labels, Limit: 32})
	if err != nil || len(rooms) != 1 || rooms[0].ID != grant.Room.ID {
		t.Fatalf("remote reply loss produced a duplicate allocation: %v %v", rooms, err)
	}

	lateToken := rand.Text()
	_, err = first.directory.withJoinClaim(ctx, filter.Key(), lateToken, func() (admission.Grant, error) {
		return admission.Grant{}, context.Canceled
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("did not establish then release the canceled coordinator claim: %v", err)
	}
	_, err = hostCall[roomdirectory.RoomView](ctx, first.directory, second.node, http.MethodPost, "/internal/v1/rooms", remoteRoomAllocation{
		Owner: session.ID, RequestID: lateToken, JoinFilterKey: filter.Key(),
		Request: roomdirectory.CreateRoom{Name: "Late request", Mode: filter.Mode, Labels: filter.Labels},
	})
	if !errors.Is(err, roomdirectory.ErrUnavailable) {
		t.Fatalf("released coordinator published a late duplicate room: %v", err)
	}
	rooms, err = first.directory.projection().Search(ctx, "", roomdirectory.SearchQuery{Mode: filter.Mode, Labels: filter.Labels, Limit: 32})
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
		room, err := second.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Full room", Mode: mode.Key, Labels: filter.Labels}, "", false)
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
	publishedRooms, err := first.directory.projection().Search(ctx, "", roomdirectory.SearchQuery{Mode: mode.Key, Labels: filter.Labels, Limit: 32})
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
	room, err := second.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Remote", Mode: filter.Mode, Labels: filter.Labels}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	// The selected host still owns another eligible room after this listing becomes private.
	changes, err := second.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Listing edit", Mode: filter.Mode, Labels: filter.Labels}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if changes.ID > room.ID {
		room, changes = changes, room // Edit the locally preferred room before it is admitted.
	}
	transport := first.directory.client.Transport
	var lost admission.Grant
	first.directory.client.Transport = roomJoinRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path != roomJoinCandidatePath {
			return transport.RoundTrip(request)
		}
		private := true
		if _, err := second.UpdateListing(ctx, changes.ID, owner.ID, false, roomdirectory.RoomListingUpdate{Unlisted: &private}); err != nil {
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
	if _, err := first.JoinOrCreate(ctx, member, filter, "Lost candidate response"); !errors.Is(err, roomdirectory.ErrUnavailable) ||
		lost.Room.ID != room.ID || lost.Ticket == "" {
		t.Fatalf("ambiguous candidate reply did not stop join after the eligible room reserved: %+v, %v", lost, err)
	}
	views, err := first.directory.projection().Search(ctx, "", roomdirectory.SearchQuery{Mode: filter.Mode, Labels: filter.Labels, Limit: 32})
	if err != nil || len(views) != 1 || views[0].ID != room.ID {
		t.Fatalf("lost candidate response created a duplicate public room: %+v, %v", views, err)
	}
	retry, err := first.JoinOrCreate(ctx, member, filter, "Retry reserved seat")
	if err != nil || retry.Ticket != lost.Ticket || !retry.ExpiresAt.Equal(lost.ExpiresAt) {
		t.Fatalf("retry did not recover the same committed ticket: %+v, %v", retry, err)
	}
}

func TestPostgresJoinExistingOnlyReservesEligibleRooms(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	mode := useMatchPolicy(rand.Text(), MatchPolicy{})
	mode.Options.Config.MaxPlayers = 1
	child := useMatchPolicy(rand.Text(), MatchPolicy{})
	child.Name, child.Parent = "Linked child", mode.Key
	persistent := useMatchPolicy(rand.Text(), MatchPolicy{})
	persistent.Persistent = true
	persistent.Options.Initial = []byte(`{}`)
	first, second, entry, worker := roomTestHostsWithWorker(t, ctx, store, mode, child, persistent)
	go func() { _ = first.network.Run(ctx) }()
	owner, _ := roomTestPlayer(t, ctx, store)
	firstPlayer, firstCharacter := roomTestPlayer(t, ctx, store)
	secondPlayer, secondCharacter := roomTestPlayer(t, ctx, store)
	filter := JoinRoomFilter{Mode: mode.Key, Labels: map[string]string{"phase": rand.Text()}}
	request := func(host *httptest.Server, player Session, character string, filter JoinRoomFilter, path string, wantStatus int) admission.Grant {
		t.Helper()
		body := existingJoinRequest(t, character, filter)
		var grant admission.Grant
		if wantStatus == http.StatusCreated {
			roomTestRequest(t, ctx, host, http.MethodPost, path, player.AccessToken, body, wantStatus, &grant)
		} else {
			var failure struct{ Code string }
			roomTestRequest(t, ctx, host, http.MethodPost, path, player.AccessToken, body, wantStatus, &failure)
			wantCode := map[int]string{http.StatusBadRequest: "invalid", http.StatusNotFound: "not_found",
				http.StatusConflict: "conflict", http.StatusForbidden: "forbidden"}
			if failure.Code != wantCode[wantStatus] {
				t.Fatalf("join returned the wrong failure code: %q", failure.Code)
			}
		}
		return grant
	}
	create := func(spec roomdirectory.CreateRoom) roomdirectory.RoomView {
		t.Helper()
		room, err := second.create(ctx, owner.ID, spec, "", false)
		if err != nil {
			t.Fatal(err)
		}
		return room
	}
	countRooms := func(mode string, expected int) {
		t.Helper()
		var count int
		if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM hosted_rooms WHERE mode_key = $1`, mode).Scan(&count); err != nil ||
			count != expected {
			t.Fatalf("joining changed the number of rooms: got %d, want %d, %v", count, expected, err)
		}
	}
	const join = "/v1/rooms/join"
	create(roomdirectory.CreateRoom{Name: "Private", Mode: mode.Key, Unlisted: true, Labels: filter.Labels})
	locked := create(roomdirectory.CreateRoom{Name: "Locked", Mode: mode.Key, Labels: filter.Labels})
	closed := false
	if _, err := second.UpdateAdmission(ctx, locked.ID, owner.ID, false, RoomAdmissionUpdate{Accepting: &closed}); err != nil {
		t.Fatal(err)
	}
	create(roomdirectory.CreateRoom{Name: "Different labels", Mode: mode.Key, Labels: map[string]string{"phase": rand.Text()}})
	request(entry, firstPlayer, firstCharacter.ID, filter, join, http.StatusNotFound)
	request(entry, firstPlayer, firstCharacter.ID, JoinRoomFilter{Mode: mode.Key, Labels: map[string]string{"unknown": "invalid"}}, join,
		http.StatusBadRequest)
	request(entry, firstPlayer, secondCharacter.ID, filter, join, http.StatusNotFound)
	countRooms(mode.Key, 3)

	public := create(roomdirectory.CreateRoom{Name: "Eligible", Mode: mode.Key, Labels: filter.Labels})
	childRoom, err := second.createRoom(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Linked child", Mode: child.Key, Unlisted: true}, "", false, public.ID, "", activityAllocation{})
	if err != nil || childRoom.ParentRoom != public.ID {
		t.Fatalf("expected an actual linked room: %v", err)
	}
	request(entry, firstPlayer, firstCharacter.ID, JoinRoomFilter{Mode: child.Key}, join, http.StatusNotFound)
	countRooms(child.Key, 1)

	type attempt struct {
		host      *Rooms
		player    Session
		character Character
		grant     admission.Grant
		err       error
	}
	start := make(chan struct{})
	results := make(chan attempt, 2)
	for _, candidate := range []attempt{{host: first, player: firstPlayer, character: firstCharacter},
		{host: second, player: secondPlayer, character: secondCharacter}} {
		go func() {
			<-start
			candidate.grant, candidate.err = candidate.host.JoinExisting(ctx, candidate.character, filter)
			results <- candidate
		}()
	}
	close(start)
	winner, loser := <-results, <-results
	if winner.err != nil {
		winner, loser = loser, winner
	}
	if winner.err != nil || winner.grant.Room.ID != public.ID || winner.grant.Character != winner.character.ID ||
		!errors.Is(loser.err, ErrNotFound) {
		t.Fatalf("two entries competing for one eligible seat should produce one grant and one not_found: winner=%v loser=%v",
			winner.err, loser.err)
	}
	replayed := request(worker, winner.player, winner.character.ID, filter, join, http.StatusCreated)
	if replayed.Ticket != winner.grant.Ticket || !replayed.ExpiresAt.Equal(winner.grant.ExpiresAt) {
		t.Fatal("the full room did not replay the existing seat")
	}
	request(entry, loser.player, loser.character.ID, filter, join, http.StatusNotFound)
	request(entry, winner.player, winner.character.ID, JoinRoomFilter{Mode: mode.Key, Labels: map[string]string{"phase": rand.Text()}},
		join, http.StatusConflict)
	countRooms(mode.Key, 4)

	persistentOwner, _ := roomTestPlayer(t, ctx, store)
	persistentRoom, err := second.create(ctx, persistentOwner.ID, roomdirectory.CreateRoom{Name: "Existing world", Mode: persistent.Key}, "", false)
	if err != nil || persistentRoom.WorldID == "" {
		t.Fatalf("failed to create the persistent fixture: %v", err)
	}
	persistentFilter := JoinRoomFilter{Mode: persistent.Key}
	request(entry, loser.player, loser.character.ID, persistentFilter, "/v1/rooms/join-or-create", http.StatusForbidden)
	persistentGrant := request(entry, loser.player, loser.character.ID, persistentFilter, join, http.StatusCreated)
	if persistentGrant.Room.ID != persistentRoom.ID || persistentGrant.Room.WorldID != persistentRoom.WorldID ||
		persistentGrant.Room.Node.ID != second.node.ID {
		t.Fatal("join-only did not reserve the existing remote persistent world")
	}
	countRooms(persistent.Key, 1)
}

func TestPostgresQuickJoinRanksRegionAndAvailableRooms(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	mode := useMatchPolicy(rand.Text(), MatchPolicy{})
	mode.PreferFilledRooms = true
	mode.Options.Config.MaxPlayers = 3
	local, remote, entry, _ := roomTestHostsWithWorker(t, ctx, store, mode)
	go func() { _ = local.network.Run(ctx) }()
	if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET region = CASE id WHEN $1 THEN 'east' ELSE 'west' END
		WHERE id IN ($1, $2)`, local.node.ID, remote.node.ID); err != nil {
		t.Fatal(err)
	}
	owner, resident := roomTestPlayer(t, ctx, store)
	group := JoinRoomFilter{Mode: mode.Key, Labels: map[string]string{"phase": rand.Text()}}
	create := func(host *Rooms) roomdirectory.RoomView {
		t.Helper()
		view, err := host.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Expedition", Mode: mode.Key, Labels: group.Labels}, "", false)
		if err != nil {
			t.Fatal(err)
		}
		return view
	}
	east, emptyWest, activeWest := create(local), create(remote), create(remote)
	if emptyWest.ID > activeWest.ID {
		emptyWest, activeWest = activeWest, emptyWest
	}
	if _, err := remote.Reserve(ctx, activeWest.ID, []Character{resident}); err != nil {
		t.Fatal(err)
	}
	if _, err := remote.publishOccupancy(ctx, activeWest.ID); err != nil {
		t.Fatal(err)
	}
	request := func(path string, player Session, character Character, filter JoinRoomFilter, wantStatus int) admission.Grant {
		t.Helper()
		var grant admission.Grant
		var output any
		if wantStatus == http.StatusCreated {
			output = &grant
		}
		roomTestRequest(t, ctx, entry, http.MethodPost, path, player.AccessToken,
			existingJoinRequest(t, character.ID, filter), wantStatus, output)
		return grant
	}
	player, character := roomTestPlayer(t, ctx, store)
	preferEast := group
	preferEast.Region = "east"
	first := request("/v1/rooms/join", player, character, preferEast, http.StatusCreated)
	if first.Room.ID != east.ID {
		t.Fatalf("east preference lost to more occupied west room: %s", first.Room.ID)
	}
	preferWest := group
	preferWest.Region = "west"
	if preferEast.Key() != preferWest.Key() {
		t.Fatal("regional preferences split the room creation coordination key")
	}
	retry := request("/v1/rooms/join-or-create", player, character, preferWest, http.StatusCreated)
	if retry.Room.ID != east.ID || retry.Ticket != first.Ticket || !retry.ExpiresAt.Equal(first.ExpiresAt) {
		t.Fatalf("a different preference displaced the existing ticket: %+v", retry)
	}
	joiner, joining := roomTestPlayer(t, ctx, store)
	best := request("/v1/rooms/join", joiner, joining, group, http.StatusCreated)
	if best.Room.ID != activeWest.ID {
		t.Fatalf("filled-room policy picked %s instead of %s", best.Room.ID, activeWest.ID)
	}
	closed := false
	for _, room := range []roomdirectory.RoomView{emptyWest, activeWest} {
		if _, err := remote.UpdateAdmission(ctx, room.ID, owner.ID, false, RoomAdmissionUpdate{Accepting: &closed}); err != nil {
			t.Fatal(err)
		}
	}
	visitor, visiting := roomTestPlayer(t, ctx, store)
	fallback := request("/v1/rooms/join-or-create", visitor, visiting, preferWest, http.StatusCreated)
	if fallback.Room.ID != east.ID {
		t.Fatalf("join-or-create did not fall back to an existing east room: %s", fallback.Room.ID)
	}
	newOwner, newCharacter := roomTestPlayer(t, ctx, store)
	preferWest.Labels = map[string]string{"phase": rand.Text()}
	created := request("/v1/rooms/join-or-create", newOwner, newCharacter, preferWest, http.StatusCreated)
	if created.Room.Node.ID != remote.node.ID {
		t.Fatalf("new allocation did not carry the west preference: %s", created.Room.Node.ID)
	}
	preferWest.Region = "invalid/region"
	request("/v1/rooms/join", newOwner, newCharacter, preferWest, http.StatusBadRequest)
}

func TestPostgresQuickJoinSkipsIncompatibleCandidates(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	entryRooms, preferred, entry, _ := roomTestHostsWithWorker(t, ctx, store)
	go func() { _ = entryRooms.network.Run(ctx) }()
	filter := JoinRoomFilter{Mode: "listing", Region: "east", Labels: map[string]string{"phase": rand.Text()}}
	current, previous := strings.Repeat("a", 64), strings.Repeat("b", 64)
	entryRooms.directory.modeFingerprints[filter.Mode] = current
	preferred.directory.modeFingerprints[filter.Mode] = previous
	if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET
		region = CASE id WHEN $1 THEN 'west' ELSE 'east' END,
		mode_fingerprints = jsonb_build_object($3::text, CASE id WHEN $1 THEN $4::text ELSE $5::text END)
		WHERE id IN ($1, $2)`, entryRooms.node.ID, preferred.node.ID, filter.Mode, current, previous); err != nil {
		t.Fatal(err)
	}
	owner, _ := roomTestPlayer(t, ctx, store)
	create := func(host *Rooms) roomdirectory.RoomView {
		t.Helper()
		room, err := host.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Public expedition", Mode: filter.Mode, Labels: filter.Labels}, "", false)
		if err != nil {
			t.Fatal(err)
		}
		return room
	}
	compatible, incompatible := create(entryRooms), create(preferred)
	var probes atomic.Int32
	transport := entryRooms.directory.client.Transport
	entryRooms.directory.client.Transport = roomJoinRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == roomJoinCandidatePath {
			probes.Add(1)
		}
		return transport.RoundTrip(request)
	})
	tryBoth := func(wantProbes int32) {
		t.Helper()
		before := probes.Load()
		for _, route := range []string{"/v1/rooms/join", "/v1/rooms/join-or-create"} {
			player, character := roomTestPlayer(t, ctx, store)
			var grant admission.Grant
			roomTestRequest(t, ctx, entry, http.MethodPost, route, player.AccessToken,
				existingJoinRequest(t, character.ID, filter), http.StatusCreated, &grant)
			if grant.Room.ID != compatible.ID || grant.Ticket == "" {
				t.Fatalf("%s did not choose the existing compatible room: %+v", route, grant)
			}
		}
		if got := probes.Load() - before; got != wantProbes {
			t.Fatalf("incompatible host received %d candidate calls, want %d", got, wantProbes)
		}
	}
	tryBoth(0)

	// Simulate a host replacement after selection by leaving its old, matching
	// fingerprint in the directory and retaining the different runtime contract.
	if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET mode_fingerprints = jsonb_build_object($2::text, $3::text)
		WHERE id = $1`, preferred.node.ID, filter.Mode, current); err != nil {
		t.Fatal(err)
	}
	tryBoth(2)

	// Explicit reservations continue to reject the mismatch as a locked room.
	_, member := roomTestPlayer(t, ctx, store)
	if _, err := entryRooms.reserveHosted(ctx, incompatible, []Character{member}, &filter); !errors.Is(err, netcode.ErrRoomLocked) {
		t.Fatalf("explicit incompatible reservation returned %v, want room locked", err)
	}
	var wrongSeats int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM hosted_seats WHERE room_id = $1`, incompatible.ID).Scan(&wrongSeats); err != nil || wrongSeats != 0 {
		t.Fatalf("incompatible room received %d seats: %v", wrongSeats, err)
	}
}

func TestPostgresJoinExistingReplaysLostCandidateGrant(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	first, second, entry, worker := roomTestHostsWithWorker(t, ctx, store)
	go func() { _ = first.network.Run(ctx) }()
	owner, _ := roomTestPlayer(t, ctx, store)
	player, character := roomTestPlayer(t, ctx, store)
	filter := JoinRoomFilter{Mode: "listing", Labels: map[string]string{"phase": rand.Text()}}
	room, err := second.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Remote", Mode: filter.Mode, Labels: filter.Labels}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	lost := make(chan admission.Grant, 1)
	transport := first.directory.client.Transport
	first.directory.client.Transport = roomJoinRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		response, err := transport.RoundTrip(request)
		if err != nil || request.URL.Path != roomJoinCandidatePath || response.StatusCode != http.StatusOK {
			return response, err
		}
		defer response.Body.Close()
		var grant admission.Grant
		if err := json.NewDecoder(response.Body).Decode(&grant); err != nil {
			return nil, err
		}
		lost <- grant
		return nil, io.ErrUnexpectedEOF
	})
	const join = "/v1/rooms/join"
	body := existingJoinRequest(t, character.ID, filter)
	var failure struct{ Code string }
	roomTestRequest(t, ctx, entry, http.MethodPost, join, player.AccessToken, body, http.StatusServiceUnavailable, &failure)
	if failure.Code != "host_unavailable" {
		t.Fatalf("ambiguous join response was reported as %q", failure.Code)
	}
	var committed admission.Grant
	select {
	case committed = <-lost:
	case <-ctx.Done():
		t.Fatal("room host did not commit a seat before losing the response")
	}
	var retry admission.Grant
	roomTestRequest(t, ctx, worker, http.MethodPost, join, player.AccessToken, body, http.StatusCreated, &retry)
	if committed.Room.ID != room.ID || retry.Room.ID != room.ID || retry.Character != character.ID ||
		retry.Ticket != committed.Ticket || !retry.ExpiresAt.Equal(committed.ExpiresAt) {
		t.Fatal("cross-entry retry did not return the original committed seat")
	}
}

func existingJoinRequest(t *testing.T, character string, filter JoinRoomFilter) string {
	t.Helper()
	data, err := json.Marshal(struct {
		JoinRoomFilter
		Character string `json:"character_id"`
	}{filter, character})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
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
