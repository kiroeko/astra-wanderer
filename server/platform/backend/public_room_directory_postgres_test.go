package backend

import (
	"context"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"
	"time"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory/rediscache"
)

func TestPostgresPublicRoomDirectoryRedisAcrossHosts(t *testing.T) {
	address := os.Getenv("ASTRA_TEST_REDIS_URL")
	if address == "" {
		t.Skip("run the disposable PostgreSQL fixture with --redis")
	}
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	cache, err := rediscache.NewRedisPublicRoomCache(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cache.Close() })
	entryRooms, host, entry, worker := roomTestHostsOnStoresWithOptions(t, ctx, store, store, HostClusterOptions{PublicDirectoryCache: cache})
	owner := roomTestSession(t, ctx, store, Player, "game")
	phase := rand.Text()
	create := func(name string, hidden bool) roomdirectory.RoomView {
		t.Helper()
		view, err := host.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: name, Mode: "listing", Unlisted: hidden,
			Labels: map[string]string{"phase": phase}}, "", false)
		if err != nil {
			t.Fatal(err)
		}
		return view
	}
	public, hidden := create("Public fixture", false), create("Hidden fixture", true)
	path := "/v1/rooms?mode=listing&sort=name&label.phase=" + phase
	list := func(server *httptest.Server, publicOnly, extra string, want ...string) {
		t.Helper()
		var views []roomdirectory.RoomView
		roomTestRequest(t, ctx, server, http.MethodGet, path+publicOnly+extra, owner.AccessToken, "", http.StatusOK, &views)
		got := lookupRoomIDs(views)
		if !slices.Equal(got, want) {
			t.Fatalf("returned rooms %v, want %v", got, want)
		}
	}
	list(entry, "&public_only=true", "", public.ID)
	list(worker, "&public_only=true", "", public.ID)
	if entryRooms.directory.publicCacheMetrics.writes.Load() != 1 || host.directory.publicCacheMetrics.hits.Load() != 1 {
		t.Fatal("two hosts did not share the same Redis public page")
	}
	list(entry, "", "", hidden.ID, public.ID)
	list(worker, "&public_only=true", "&offset=1")
	if host.directory.publicCacheMetrics.hits.Load() != 1 || host.directory.publicCacheMetrics.misses.Load() != 0 {
		t.Fatal("an offset page used the shared cache")
	}
	stream, stop := openLobbyStream(t, ctx, worker, owner, phase)
	if baseline := readLobbyStream(t, stream, "rooms_snapshot"); !slices.Equal(lookupRoomIDs(baseline.Rooms), []string{public.ID}) {
		t.Fatalf("lobby warm baseline %v", baseline.Rooms)
	}
	stop()
	if host.directory.publicCacheMetrics.hits.Load() != 2 {
		t.Fatal("public lobby and HTTP search did not share a cache page")
	}
	topic := roomdirectory.ModeTopic("listing")
	versions := map[string]uint64{topic: 0, roomdirectory.Topic: 0}
	if err := store.liveVersions(ctx, versions); err != nil {
		t.Fatal(err)
	}
	key := host.directory.publicRoomPageKey(roomdirectory.SearchQuery{Mode: "listing", Sort: "name", Limit: 256, Labels: map[string]string{"phase": phase}},
		roomLobbyRevision{scope: versions[topic], hosts: versions[roomdirectory.Topic]})
	if err := cache.Put(ctx, key, []byte("invalid cache data"), 2*time.Second); err != nil {
		t.Fatal(err)
	}
	list(worker, "&public_only=true", "", public.ID)
	if host.directory.publicCacheMetrics.misses.Load() != 1 || host.directory.publicCacheMetrics.writes.Load() != 1 {
		t.Fatal("invalid data did not fall back to PostgreSQL and rebuild")
	}
	value, err := cache.Get(ctx, key)
	if err != nil || len(value) == 0 {
		t.Fatal("relisted Redis cache page missing", err)
	}
	unlisted := true
	if _, err := host.UpdateListing(ctx, public.ID, owner.ID, false, roomdirectory.RoomListingUpdate{Unlisted: &unlisted}); err != nil {
		t.Fatal(err)
	}
	// The old entry may still exist in Redis. New reads use the committed revision.
	list(entry, "&public_only=true", "")
	list(worker, "&public_only=true", "")
	list(worker, "", "", hidden.ID, public.ID)
	unlisted = false
	if _, err := host.UpdateListing(ctx, public.ID, owner.ID, false, roomdirectory.RoomListingUpdate{Unlisted: &unlisted}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp() + INTERVAL '1 second'
		WHERE id = $1`, host.node.ID); err != nil {
		t.Fatal(err)
	}
	hits := host.directory.publicCacheMetrics.hits.Load()
	list(entry, "&public_only=true", "", public.ID)
	list(worker, "&public_only=true", "", public.ID)
	if host.directory.publicCacheMetrics.hits.Load() != hits+1 {
		t.Fatal("the short-lived host did not enter the Redis public page")
	}
	for {
		var expired bool
		if err := store.db.QueryRowContext(ctx, `SELECT lease_until <= clock_timestamp() FROM room_hosts WHERE id=$1`, host.node.ID).Scan(&expired); err != nil {
			t.Fatal(err)
		}
		if expired {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("fixture lease did not expire: %v", ctx.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
	list(worker, "&public_only=true", "")
}

func TestSignedPublicRoomCacheRejectsReplayedOrPrivatePages(t *testing.T) {
	d := roomDirectory{}
	public := roomdirectory.RoomView{ID: "room"}
	for name, rooms := range map[string][]roomdirectory.RoomView{
		"unlisted": {{ID: "room", CreateRoom: roomdirectory.CreateRoom{Unlisted: true}}},
		"personal": {{ID: "room", CreateRoom: roomdirectory.CreateRoom{Personal: true}}},
		"child":    {{ID: "room", ParentRoom: "parent"}},
	} {
		if _, valid := d.decodePublicRoomPage("active", d.encodePublicRoomPage("active", rooms, time.Now().Add(time.Second)), 1); valid {
			t.Fatalf("cached %s projection passed public validation", name)
		}
	}
	data := d.encodePublicRoomPage("old-revision", []roomdirectory.RoomView{public}, time.Now().Add(time.Second))
	if _, valid := d.decodePublicRoomPage("new-revision", data, 1); valid {
		t.Fatal("a valid old cache record was replayed with a new revision")
	}
	data = d.encodePublicRoomPage("active", []roomdirectory.RoomView{public}, time.Now().Add(-time.Second))
	if _, valid := d.decodePublicRoomPage("active", data, 1); valid {
		t.Fatal("expired signed cache record was accepted")
	}
}
