package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func roomTestHosts(t *testing.T, ctx context.Context, store *Store) (*Rooms, *Rooms, *httptest.Server) {
	t.Helper()
	first, second, entry, _ := roomTestHostsWithWorker(t, ctx, store)
	return first, second, entry
}

func roomTestHostsWithWorker(t *testing.T, ctx context.Context, store *Store, extraModes ...Mode) (*Rooms, *Rooms, *httptest.Server, *httptest.Server) {
	t.Helper()
	return roomTestHostsOnStores(t, ctx, store, store, extraModes...)
}

func roomTestHostsOnStores(t *testing.T, ctx context.Context, entryStore, workerStore *Store, extraModes ...Mode) (*Rooms, *Rooms, *httptest.Server, *httptest.Server) {
	return roomTestHostsOnStoresWithOptions(t, ctx, entryStore, workerStore, HostClusterOptions{}, extraModes...)
}

func roomTestHostsOnStoresWithOptions(t *testing.T, ctx context.Context, entryStore, workerStore *Store, options HostClusterOptions, extraModes ...Mode) (*Rooms, *Rooms, *httptest.Server, *httptest.Server) {
	t.Helper()
	key := rand.Text() + rand.Text()
	modes := append([]Mode{{Key: "listing", Labels: []string{"phase", "zone"}, Options: netcode.RoomOptions{
		Config:   netcode.DefaultRoomConfig(),
		NewWorld: func([]byte) (netcode.World, error) { return idleWorld{}, nil },
	}}}, extraModes...)
	createHost := func(store *Store) (*Rooms, *httptest.Server) {
		t.Helper()
		apiServer := httptest.NewUnstartedServer(nil)
		t.Cleanup(apiServer.Close)
		config := netcode.DefaultServerConfig(nil)
		config.RequireReservations = true
		network, err := netcode.NewServer(idleTransport{}, config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = network.Close() })
		rooms, err := NewRooms(network, roomdirectory.Node{
			ID: rand.Text(), API: "http://" + apiServer.Listener.Addr().String(), UDP: "127.0.0.1:7000",
		}, modes)
		if err != nil {
			t.Fatal(err)
		}
		if err := publishTestCluster(ctx, rooms, store, key, options); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = rooms.ReleaseHost(context.Background()) })
		api, err := NewAPI(store, rooms, APIOptions{Templates: []CharacterTemplate{
			{Key: "fixture", Name: "Fixture", Initial: json.RawMessage(`{}`)},
		}})
		if err != nil {
			t.Fatal(err)
		}
		apiServer.Config.Handler = api
		apiServer.Start()
		return rooms, apiServer
	}
	first, entry := createHost(entryStore)
	second, worker := createHost(workerStore)
	go func() { _ = second.network.Run(ctx) }()
	return first, second, entry, worker
}

func roomTestSession(t *testing.T, ctx context.Context, store *Store, role Role, scope string) Session {
	t.Helper()
	username, password := strings.ToLower(rand.Text()), rand.Text()
	if _, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: username, Email: username + "@example.test", DisplayName: "Listing fixture", Password: password}, role); err != nil {
		t.Fatal(err)
	}
	session, err := store.login(ctx, username, password, scope)
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func roomTestRequest(t *testing.T, ctx context.Context, entry *httptest.Server, method, path, token, body string, want int, output any, key ...string) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, entry.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	if len(key) != 0 {
		req.Header.Set("Idempotency-Key", key[0])
	}
	resp, err := entry.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != want {
		data, _ := io.ReadAll(resp.Body)
		t.Fatalf("%s %s returned %d (want %d): %s", method, path, resp.StatusCode, want, data)
	}
	if output != nil {
		if err := json.NewDecoder(resp.Body).Decode(output); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPostgresRoomListingUpdateAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	first, second, entry := roomTestHosts(t, ctx, store)

	owner, other, operator := roomTestSession(t, ctx, store, Player, "game"), roomTestSession(t, ctx, store, Player, "game"), roomTestSession(t, ctx, store, Operator, "operator")
	created := roomdirectory.CreateRoom{Name: "Fixture room", Mode: "listing", Labels: map[string]string{"phase": "waiting", "zone": "east"}}
	requestID := rand.Text()
	room, err := second.create(ctx, owner.ID, created, requestID, false)
	if err != nil {
		t.Fatal(err)
	}
	runtimeRoom, ok := second.network.Room(room.ID)
	if !ok {
		t.Fatal("missing runtime room")
	}
	if err := runtimeRoom.SetAccepting(ctx, false); err != nil {
		t.Fatal(err)
	}
	stale, err := second.Get(room.ID)
	if err != nil {
		t.Fatal(err)
	}

	listed := func(viewer Session, filter string, want bool) {
		t.Helper()
		var results []roomdirectory.RoomView
		roomTestRequest(t, ctx, entry, http.MethodGet, "/v1/rooms?mode=listing"+filter, viewer.AccessToken, "", http.StatusOK, &results)
		for _, item := range results {
			if item.ID == room.ID {
				if !want {
					t.Fatalf("room %s should be excluded for %s", room.ID, filter)
				}
				return
			}
		}
		if want {
			t.Fatalf("room %s should be listed for %s", room.ID, filter)
		}
	}
	revision := func() uint64 {
		t.Helper()
		var value uint64
		if err := store.db.QueryRowContext(ctx, `SELECT revision FROM live_topics WHERE topic = $1`, roomdirectory.ModeTopic(room.Mode)).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}

	route := "/v1/rooms/" + room.ID + "/listing"
	adminRoute := "/v1/admin/rooms/" + room.ID + "/listing"
	listed(other, "&label.phase=waiting", true)
	roomTestRequest(t, ctx, entry, http.MethodPatch, route, other.AccessToken, `{"labels":{"phase":"playing"}}`, http.StatusForbidden, nil)
	roomTestRequest(t, ctx, entry, http.MethodPatch, route, owner.AccessToken, `{"labels":{"undeclared":"value"}}`, http.StatusBadRequest, nil)
	roomTestRequest(t, ctx, entry, http.MethodPatch, route, owner.AccessToken, `{}`, http.StatusBadRequest, nil)
	before := revision()
	var updated roomdirectory.RoomView
	roomTestRequest(t, ctx, entry, http.MethodPatch, route, owner.AccessToken, `{"labels":{"phase":"playing"}}`, http.StatusOK, &updated)
	if updated.ID != room.ID || updated.Accepting || updated.Labels["phase"] != "playing" || len(updated.Labels) != 1 {
		t.Fatalf("listing update changed room identity, admission, or failed to replace labels: %+v", updated)
	}
	if revision() != before+1 {
		t.Fatal("room topic was not advanced with the listing")
	}
	roomTestRequest(t, ctx, entry, http.MethodPatch, route, owner.AccessToken, `{"labels":{"phase":"playing"}}`, http.StatusOK, nil)
	if revision() != before+1 {
		t.Fatal("same update caused a second directory notification")
	}
	// A maintenance tick can hold a view sampled before the listing edit.
	if err := roomdirectory.PatchOccupancy(ctx, store.db, second.directory.node.ID, second.directory.incarnation, map[string]roomdirectory.Occupancy{stale.ID: roomdirectory.RoomOccupancy(stale)}); err != nil {
		t.Fatal(err)
	}
	listed(other, "&label.phase=waiting", false)
	listed(other, "&label.zone=east", false)
	listed(other, "&label.phase=playing", true)
	listed(other, "&label.phase=playing&min_seats=1", false)
	replayed, err := first.Create(ctx, owner.ID, created, requestID)
	if err != nil || replayed.ID != room.ID || replayed.Labels["phase"] != "playing" {
		t.Fatalf("original create key did not return the current listing of the same room: %+v, %v", replayed, err)
	}
	changedRequest := created
	changedRequest.Labels = updated.Labels
	if _, err := first.Create(ctx, owner.ID, changedRequest, requestID); !errors.Is(err, ErrConflict) {
		t.Fatalf("create key was accepted with different creation fields: %v", err)
	}
	if _, err := second.create(ctx, owner.ID, created, requestID, false); err != nil {
		t.Fatalf("original create key failed on the owner node: %v", err)
	}

	roomTestRequest(t, ctx, entry, http.MethodPatch, adminRoute, operator.AccessToken, `{"unlisted":true}`, http.StatusOK, nil, rand.Text())
	listed(other, "", false)
	listed(other, "&label.phase=playing", false)
	listed(owner, "&label.phase=playing", true)
	roomTestRequest(t, ctx, entry, http.MethodGet, "/v1/rooms/"+room.ID, other.AccessToken, "", http.StatusOK, &updated)
	if !updated.Unlisted || updated.Labels["phase"] != "playing" {
		t.Fatalf("direct lookup lost listing state: %+v", updated)
	}
	roomTestRequest(t, ctx, entry, http.MethodPatch, route, owner.AccessToken, `{"labels":{},"unlisted":false}`, http.StatusOK, nil)
	listed(other, "", true)
	listed(other, "&label.phase=playing", false)

	if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp() - INTERVAL '1 second' WHERE id = $1`, second.node.ID); err != nil {
		t.Fatal(err)
	}
	_, err = second.UpdateListing(ctx, room.ID, owner.ID, false, roomdirectory.RoomListingUpdate{Labels: map[string]string{"phase": "expired"}})
	if !errors.Is(err, roomdirectory.ErrUnavailable) {
		t.Fatalf("expired host was able to update the listing: %v", err)
	}
}
