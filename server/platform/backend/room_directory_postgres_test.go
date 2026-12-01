package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresRoomHostLeasesAndAtomicPlacement(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	lobby := rand.Text()
	key := rand.Text() + rand.Text()
	createHost := func(id string) *Rooms {
		return newDirectoryTestHost(t, id)
	}
	first, second, duplicate := createHost(lobby), createHost(rand.Text()), createHost(lobby)
	for _, fixture := range []struct {
		host  *Rooms
		store *Store
	}{{first, store}, {second, peer}} {
		node := fixture.host
		if err := publishTestCluster(ctx, node, fixture.store, key, HostClusterOptions{}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { node.ReleaseHost(context.Background()) })
	}
	if err := publishTestCluster(ctx, duplicate, store, key, HostClusterOptions{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("two incarnations own the same lease: %v", err)
	}
	username := strings.ToLower(rand.Text())
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: username, DisplayName: "Cluster fixture", Password: rand.Text()}, Player)
	if err != nil {
		t.Fatal(err)
	}
	left, err := store.CreateCharacter(ctx, account.ID, "First", "vanguard", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	right, err := store.CreateCharacter(ctx, account.ID, "Second", "vanguard", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	// Force the new seat to sort before the occupied seat. A failed batch
	// must undo an insertion that has already executed in the transaction.
	if left.ID < right.ID {
		left, right = right, left
	}
	rooms := make([]roomdirectory.RoomView, 0, 2)
	for _, host := range []*Rooms{first, second} {
		room := roomdirectory.RoomView{ID: rand.Text(), Owner: account.ID, Node: host.node, Capacity: 8, Accepting: true,
			CreateRoom: roomdirectory.CreateRoom{Name: "Cluster fixture", Mode: "arena"}}
		if err := host.directory.publish(ctx, room, "", "", false); err != nil {
			t.Fatal(err)
		}
		rooms = append(rooms, room)
	}
	if bans, err := first.directory.seats().BannedAccounts(ctx, first.directory.node.ID); len(bans) != 0 || err != nil {
		t.Fatalf("unexpected bans: %v %v", bans, err)
	}

	results := make(chan error, 2)
	for i, host := range []*Rooms{first, second} {
		go func() {
			results <- host.directory.seats().Claim(ctx, host.directory.seatAuthority(), rooms[i].ID, admissionMembers([]Character{left}))
		}()
	}
	wins, conflicts := 0, 0
	for range 2 {
		switch err := <-results; {
		case err == nil:
			wins++
		case errors.Is(err, admission.ErrConflict):
			conflicts++
		default:
			t.Fatal(err)
		}
	}
	if wins != 1 || conflicts != 1 {
		t.Fatalf("cross-host placement won %d times with %d conflicts", wins, conflicts)
	}
	placedFirst, err := first.directory.seats().Contains(ctx, rooms[0].ID, left.ID)
	if err != nil {
		t.Fatal(err)
	}
	winner, loser := first, second
	active, other := rooms[0], rooms[1]
	if !placedFirst {
		winner, loser = loser, winner
		active, other = other, active
	}
	stale := loser.directory.seatAuthority()
	stale.Incarnation = rand.Text()
	if err := loser.directory.seats().Claim(ctx, stale, other.ID, admissionMembers([]Character{right})); !errors.Is(err, roomdirectory.ErrUnavailable) {
		t.Fatalf("a stale host incarnation could start a group claim: %v", err)
	}
	if err := loser.directory.seats().Claim(ctx, loser.directory.seatAuthority(), other.ID, admissionMembers([]Character{right, left})); !errors.Is(err, admission.ErrConflict) {
		t.Fatalf("party claim with a member on another host: %v", err)
	}
	if held, err := loser.directory.seats().Contains(ctx, other.ID, right.ID); held || err != nil {
		t.Fatalf("failed party claim kept a partial seat: %v %v", held, err)
	}
	checkPlacementWhileRenewing(t, ctx, store, winner.node.ID, admission.ErrConflict, func() error {
		return loser.directory.seats().Claim(ctx, loser.directory.seatAuthority(), other.ID, admissionMembers([]Character{left}))
	})
	if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp() - INTERVAL '1 second' WHERE id = $1`, winner.node.ID); err != nil {
		t.Fatal(err)
	}
	if err := winner.directory.renew(ctx); !errors.Is(err, roomdirectory.ErrUnavailable) || winner.LeaseActive() {
		t.Fatalf("expired host was not fenced: %v", err)
	}
	if _, err := loser.directory.room(ctx, active.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired host is still listed: %v", err)
	}
	if err := loser.directory.seats().Claim(ctx, loser.directory.seatAuthority(), other.ID, admissionMembers([]Character{left, right})); err != nil {
		t.Fatalf("expired host still held the character before sweeping: %v", err)
	}
	if err := loser.refreshDirectory(ctx); err != nil {
		t.Fatal(err)
	}
	for _, character := range []Character{left, right} {
		if held, err := loser.directory.seats().Contains(ctx, other.ID, character.ID); err != nil || !held {
			t.Fatalf("sweeping the dead host removed the replacement seat: %v, %v", held, err)
		}
	}
}

func TestPostgresRoomPublishReusesExpiredKeysBeforeSweeping(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	newHost := func() *Rooms {
		return newDirectoryTestHost(t, rand.Text())
	}
	old, replacement := newHost(), newHost()
	key := rand.Text() + rand.Text()
	for _, host := range []*Rooms{old, replacement} {
		if err := publishTestCluster(ctx, host, store, key, HostClusterOptions{}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { host.ReleaseHost(context.Background()) })
	}
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: "Room recovery", Password: rand.Text()}, Player)
	if err != nil {
		t.Fatal(err)
	}
	world, err := store.openWorld(ctx, account.ID, "farm", []byte(`{"plots":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	views := []roomdirectory.RoomView{
		{ID: rand.Text(), Owner: account.ID, Node: old.node, Capacity: 2, Accepting: true, CreateRoom: roomdirectory.CreateRoom{Name: "Request", Mode: "arena"}},
		{ID: rand.Text(), Owner: account.ID, Node: old.node, Capacity: 2, Accepting: true, WorldID: world.ID,
			CreateRoom: roomdirectory.CreateRoom{Name: "Persistent", Mode: "farm"}},
	}
	keys := []string{rand.Text(), ""}
	next := slices.Clone(views)
	for index, view := range views {
		if err := old.directory.publish(ctx, view, keys[index], "", false); err != nil {
			t.Fatal(err)
		}
		next[index].ID, next[index].Node = rand.Text(), replacement.node
		if err := replacement.directory.publish(ctx, next[index], keys[index], "", false); !errors.Is(err, ErrConflict) {
			t.Fatalf("live key was stolen by another host: %v", err)
		}
	}
	checkPlacementWhileRenewing(t, ctx, store, old.node.ID, ErrConflict, func() error {
		return replacement.directory.publish(ctx, next[0], keys[0], "", false)
	})
	if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp() - INTERVAL '1 second' WHERE id = $1`, old.node.ID); err != nil {
		t.Fatal(err)
	}
	for index, view := range next {
		if err := replacement.directory.publish(ctx, view, keys[index], "", false); err != nil {
			t.Fatalf("expired conflict prevented replacement room before maintenance: %v", err)
		}
	}
	var expiredHostExists bool
	if err := store.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM room_hosts WHERE id = $1)`, old.node.ID).Scan(&expiredHostExists); err != nil || !expiredHostExists {
		t.Fatalf("fixture unexpectedly removed the host without maintenance: %v, %v", expiredHostExists, err)
	}
	if err := replacement.refreshDirectory(ctx); err != nil {
		t.Fatal(err)
	}
	for _, view := range next {
		if got, err := replacement.directory.room(ctx, view.ID); err != nil || got.Node.ID != replacement.node.ID || got.WorldID != view.WorldID {
			t.Fatalf("sweeping the dead host affected the replacement room: %v, %v", got, err)
		}
	}
}

func newDirectoryTestHost(t *testing.T, id string) *Rooms {
	t.Helper()
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true
	network, err := netcode.NewServer(idleTransport{}, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = network.Close() })
	modes := []Mode{{Key: "arena", Options: netcode.RoomOptions{
		Config:   netcode.DefaultRoomConfig(),
		NewWorld: func([]byte) (netcode.World, error) { return idleWorld{}, nil },
	}}}
	rooms, err := NewRooms(network, roomdirectory.Node{ID: id, API: "http://127.0.0.1:7080", UDP: "127.0.0.1:7000"}, modes)
	if err != nil {
		t.Fatal(err)
	}
	return rooms
}

func checkPlacementWhileRenewing(t *testing.T, ctx context.Context, store *Store, host string, conflict error, place func() error) {
	t.Helper()
	// Expose the old timestamp to competing readers while a valid renewal has
	// already locked the row and will commit a future timestamp.
	if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp() + INTERVAL '1 second' WHERE id = $1`, host); err != nil {
		t.Fatal(err)
	}
	renewal, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer renewal.Rollback()
	var pid int
	if err := renewal.QueryRowContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp() + INTERVAL '12 seconds'
		WHERE id = $1 AND lease_until > clock_timestamp() RETURNING pg_backend_pid()`, host).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `SELECT pg_sleep(GREATEST(0, EXTRACT(EPOCH FROM lease_until - clock_timestamp())))
		FROM room_hosts WHERE id = $1`, host); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- place() }()
	for {
		select {
		case err := <-result:
			t.Fatalf("placement completed before the competing lease renewal resolved: %v", err)
		default:
		}
		var blocked bool
		if err := store.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := renewal.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, conflict) {
		t.Fatalf("placement stole the room or seat from a renewed host: %v", err)
	}
}

func publishTestCluster(ctx context.Context, rooms *Rooms, store *Store, key string, options HostClusterOptions) error {
	if err := rooms.ConfigureCluster(ctx, store, key, options); err != nil {
		return err
	}
	return rooms.PublishHost(ctx)
}
