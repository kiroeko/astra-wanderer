package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestPostgresRoomHostLeasesAndAtomicPlacement(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	lobby := rand.Text()
	key := rand.Text() + rand.Text()
	createHost := func(id string) *Rooms {
		return &Rooms{node: Node{ID: id, API: "http://127.0.0.1:7080", UDP: "127.0.0.1:7000"}}
	}
	first, second, duplicate := createHost(lobby), createHost(rand.Text()), createHost(lobby)
	for _, node := range []*Rooms{first, second} {
		if err := node.EnableCluster(ctx, store, key); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { node.ReleaseHost(context.Background()) })
	}
	if err := duplicate.EnableCluster(ctx, store, key); !errors.Is(err, ErrConflict) {
		t.Fatalf("two incarnations own the same lease: %v", err)
	}
	email := strings.ToLower(rand.Text()) + "@example.test"
	account, err := store.CreateAccount(ctx, email, "Cluster fixture", rand.Text(), Player)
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
	rooms := make([]RoomView, 0, 2)
	for _, host := range []*Rooms{first, second} {
		room := RoomView{ID: rand.Text(), Owner: account.ID, Node: host.node, Capacity: 8, Accepting: true,
			CreateRoom: CreateRoom{Name: "Cluster fixture", Mode: "arena"}}
		if err := host.directory.publish(ctx, room, "", ""); err != nil {
			t.Fatal(err)
		}
		rooms = append(rooms, room)
	}
	if bans, err := first.directory.bannedAccounts(ctx); len(bans) != 0 || err != nil {
		t.Fatalf("unexpected bans: %v %v", bans, err)
	}

	results := make(chan error, 2)
	for i, host := range []*Rooms{first, second} {
		go func() { results <- host.directory.claim(ctx, rooms[i].ID, []Character{left}) }()
	}
	wins, conflicts := 0, 0
	for range 2 {
		switch err := <-results; {
		case err == nil:
			wins++
		case errors.Is(err, ErrConflict):
			conflicts++
		default:
			t.Fatal(err)
		}
	}
	if wins != 1 || conflicts != 1 {
		t.Fatalf("cross-host placement won %d times with %d conflicts", wins, conflicts)
	}
	placedFirst, err := first.directory.hasSeat(ctx, rooms[0].ID, left.ID)
	if err != nil {
		t.Fatal(err)
	}
	winner, loser := first, second
	active, other := rooms[0], rooms[1]
	if !placedFirst {
		winner, loser = loser, winner
		active, other = other, active
	}
	if err := loser.directory.claim(ctx, other.ID, []Character{right, left}); !errors.Is(err, ErrConflict) {
		t.Fatalf("party claim with a member on another host: %v", err)
	}
	if held, err := loser.directory.hasSeat(ctx, other.ID, right.ID); held || err != nil {
		t.Fatalf("failed party claim kept a partial seat: %v %v", held, err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp() - INTERVAL '1 second' WHERE id = $1`, winner.node.ID); err != nil {
		t.Fatal(err)
	}
	if err := winner.directory.renew(ctx); !errors.Is(err, errHostUnavailable) || winner.LeaseActive() {
		t.Fatalf("expired host was not fenced: %v", err)
	}
	if _, err := loser.directory.room(ctx, active.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired host is still listed: %v", err)
	}
	if err := loser.refreshDirectory(ctx); err != nil {
		t.Fatal(err)
	}
	if err := loser.directory.claim(ctx, other.ID, []Character{left, right}); err != nil {
		t.Fatalf("expired host still held the character: %v", err)
	}
}
