package backend

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresTrustedRoomDirectoryAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	a, b, entry, remote := roomTestHostsWithWorker(t, ctx, store, operatorTestChildMode())
	owner, character := roomTestPlayer(t, ctx, store)
	zone := strings.ToLower(rand.Text())
	create := func(host *Rooms, hidden bool) roomdirectory.RoomView {
		t.Helper()
		room, err := host.Create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Shared Directory", Mode: "listing", Unlisted: hidden,
			Labels: map[string]string{"phase": "waiting", "zone": zone}}, "")
		if err != nil {
			t.Fatal(err)
		}
		return room
	}
	local, authority, hidden := create(a, false), create(b, false), create(b, true)
	child, err := b.createRoom(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Linked Directory", Mode: "inner-listing", Unlisted: true}, "", false, authority.ID, "", activityAllocation{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Get(authority.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("local Get returned a remote room: %v", err)
	}
	if list := a.List(owner.ID, "listing", true); len(list) != 1 || list[0].ID != local.ID {
		t.Fatalf("local List changed: %+v", list)
	}
	if view, err := a.GetClusterRoom(ctx, child.ID); err != nil || view.ID != child.ID || view.Parent != authority.ID ||
		view.Node.ID != b.node.ID || view.Listed {
		t.Fatalf("remote child summary: %+v, %v", view, err)
	}
	if view, err := a.GetClusterRoom(ctx, hidden.ID); err != nil || view.ID != hidden.ID || !view.Unlisted || view.Listed {
		t.Fatalf("remote unlisted summary: %+v, %v", view, err)
	}

	search := func(host *Rooms, query roomdirectory.RoomDirectoryQuery, want ...string) roomdirectory.RoomDirectoryPage {
		t.Helper()
		page, err := host.SearchClusterRooms(ctx, query)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(page.Rooms))
		for _, room := range page.Rooms {
			ids = append(ids, room.ID)
		}
		if page.Rooms == nil || !slices.Equal(ids, want) {
			t.Fatalf("wanted %v, got %+v", want, page)
		}
		return page
	}
	expected := []string{local.ID, authority.ID}
	slices.Sort(expected)
	zero := 0
	query := roomdirectory.RoomDirectoryQuery{
		Mode: "listing", Name: " sHARED ", Visibility: roomdirectory.RoomDirectoryPublic, Labels: map[string]string{"zone": zone, "phase": "waiting"},
		MaxConnected: &zero, Limit: 1,
	}
	first := search(a, query, expected[0])
	if first.Next == "" {
		t.Fatal("first page has no cursor")
	}
	query.After = first.Next
	if second := search(b, query, expected[1]); second.Next != "" {
		t.Fatalf("last page issued cursor: %+v", second)
	}
	query.Visibility = roomdirectory.RoomDirectoryUnlisted
	if _, err := a.SearchClusterRooms(ctx, query); !errors.Is(err, ErrInvalid) {
		t.Fatalf("cursor accepted new visibility: %v", err)
	}
	query.After, query.Node = "", b.node.ID
	search(a, query, hidden.ID)
	search(a, roomdirectory.RoomDirectoryQuery{Visibility: roomdirectory.RoomDirectoryChild, Node: b.node.ID}, child.ID)

	roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/rooms/"+authority.ID+"/reservations", owner.AccessToken,
		fmt.Sprintf("{%q:%q}", "character_id", character.ID), http.StatusCreated, nil)
	if err := b.refreshOccupancy(ctx); err != nil {
		t.Fatal(err)
	}
	if page := search(a, roomdirectory.RoomDirectoryQuery{ID: authority.ID, MaxConnected: &zero}, authority.ID); page.Rooms[0].Reserved != 1 {
		t.Fatalf("remote reservation not published or counted as connected: %+v", page)
	}
	one := 1
	search(a, roomdirectory.RoomDirectoryQuery{ID: authority.ID, MinConnected: &one, MaxConnected: &one})
	for _, invalid := range []roomdirectory.RoomDirectoryQuery{
		{ID: "contains spaces"}, {Limit: 101}, {After: "tampered"}, {Visibility: "unsupported"},
		{MinConnected: &one, MaxConnected: &zero}, {Labels: map[string]string{"Uppercase": "waiting"}},
	} {
		if _, err := a.SearchClusterRooms(ctx, invalid); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid trusted query %+v: %v", invalid, err)
		}
	}
	if _, err := a.GetClusterRoom(ctx, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty exact lookup: %v", err)
	}
	execAccountPurgeFixture(t, store, "DELETE FROM room_listings WHERE room_id=$1", authority.ID)
	if view, err := a.GetClusterRoom(ctx, authority.ID); err != nil || view.Listed || view.Unlisted {
		t.Fatalf("authority with absent discovery projection: %+v, %v", view, err)
	}
	if err := b.Close(ctx, child.ID, owner.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := a.GetClusterRoom(ctx, child.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("closed child remains in cluster: %v", err)
	}

	remote.Close()
	search(a, roomdirectory.RoomDirectoryQuery{Node: b.node.ID, Visibility: roomdirectory.RoomDirectoryPublic}, authority.ID)
	execAccountPurgeFixture(t, store, "UPDATE room_hosts SET lease_until=statement_timestamp() WHERE id=$1", b.node.ID)
	if _, err := a.GetClusterRoom(ctx, authority.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired authority remains in cluster: %v", err)
	}
	search(a, roomdirectory.RoomDirectoryQuery{Node: b.node.ID})
}

func TestPostgresRoomDirectoryContextualNameCase(t *testing.T) {
	store := testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
	defer stop()
	standalone := newDirectoryTestHost(t, rand.Text())
	cluster := newDirectoryTestHost(t, rand.Text())
	if err := publishTestCluster(ctx, cluster, store, rand.Text()+rand.Text(), HostClusterOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cluster.ReleaseHost(context.Background()) })
	owner := roomTestSession(t, ctx, store, Player, "game")
	for _, fixture := range []struct {
		name string
		host *Rooms
	}{{"PostgreSQL", cluster}, {"standalone", standalone}} {
		t.Run(fixture.name, func(t *testing.T) {
			var ids []string
			for _, name := range []string{"ΟΣ", "ΟΣ arch"} {
				room, err := fixture.host.Create(ctx, owner.ID, roomdirectory.CreateRoom{Name: name, Mode: "arena"}, "")
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, room.ID)
			}
			slices.Sort(ids)
			query := roomdirectory.RoomDirectoryQuery{Name: "ος", Node: fixture.host.node.ID, Limit: 1}
			first, err := fixture.host.SearchClusterRooms(ctx, query)
			if err != nil || len(first.Rooms) != 1 || first.Rooms[0].ID != ids[0] || first.Next == "" {
				t.Fatalf("contextual name filter returned %+v: %v", first, err)
			}
			query.After = first.Next
			second, err := fixture.host.SearchClusterRooms(ctx, query)
			if err != nil || len(second.Rooms) != 1 || second.Rooms[0].ID != ids[1] || second.Next != "" {
				t.Fatalf("contextual name filter could not continue: %+v %v", second, err)
			}
		})
	}
}
