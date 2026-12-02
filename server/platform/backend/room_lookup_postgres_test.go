package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	roomhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/rooms"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresRoomLookupAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	childMode := useMatchPolicy(rand.Text(), MatchPolicy{})
	childMode.Name, childMode.Parent = "Lookup child", "listing"
	local, remote, entry, worker := roomTestHostsWithWorker(t, ctx, store, childMode)
	owner := roomTestSession(t, ctx, store, Player, "game")
	peer := roomTestSession(t, ctx, store, Player, "game")
	operator := roomTestSession(t, ctx, store, Operator, "operator")

	localPublic := makeLookupRoom(t, ctx, local, owner.ID, "listing", "", false)
	ownerPrivate := makeLookupRoom(t, ctx, local, owner.ID, "listing", "", true)
	remotePublic := makeLookupRoom(t, ctx, remote, owner.ID, "listing", "", false)
	peerPrivate := makeLookupRoom(t, ctx, remote, peer.ID, "listing", "", true)
	child := makeLookupRoom(t, ctx, remote, owner.ID, childMode.Key, remotePublic, false)
	deleted := makeLookupRoom(t, ctx, remote, owner.ID, "listing", "", false)
	missing := rand.Text()
	const path = "/v1/rooms/lookup"

	lookup := func(host *httptest.Server, viewer Session, ids, expected []string) {
		t.Helper()
		body, err := json.Marshal(map[string][]string{"ids": ids})
		if err != nil {
			t.Fatal(err)
		}
		var got []roomdirectory.RoomView
		roomTestRequest(t, ctx, host, http.MethodPost, path, viewer.AccessToken, string(body), http.StatusOK, &got)
		if got == nil || !slices.Equal(lookupRoomIDs(got), expected) {
			t.Fatalf("room discovery got %v, want %v", lookupRoomIDs(got), expected)
		}
	}
	forward := []string{remotePublic, peerPrivate, child, missing, ownerPrivate, localPublic, deleted, remotePublic, ownerPrivate}
	reverse := slices.Clone(forward[:len(forward)-2])
	slices.Reverse(reverse)
	lookup(entry, owner, forward, []string{remotePublic, ownerPrivate, localPublic, deleted})
	lookup(worker, owner, reverse, []string{deleted, localPublic, ownerPrivate, remotePublic})
	lookup(entry, peer, forward, []string{remotePublic, peerPrivate, localPublic, deleted})
	lookup(worker, peer, reverse, []string{deleted, localPublic, peerPrivate, remotePublic})
	lookup(entry, owner, []string{missing, child, peerPrivate, missing}, nil)

	valid := fmt.Sprintf(`{"ids":[%q]}`, remotePublic)
	roomTestRequest(t, ctx, entry, http.MethodPost, path, "", valid, http.StatusUnauthorized, nil)
	roomTestRequest(t, ctx, worker, http.MethodPost, path, operator.AccessToken, valid, http.StatusForbidden, nil)
	for _, body := range []string{
		`{}`,
		`null`,
		`{"ids":null}`,
		`{"ids":[]}`,
		`{"ids":[""]}`,
		`{"ids":["contains /"]}`,
		`{"ids":[25]}`,
		fmt.Sprintf(`{"ids":[%q,null]}`, remotePublic),
		fmt.Sprintf(`{"ids":[%q]}`, strings.Repeat("x", 65)),
	} {
		roomTestRequest(t, ctx, entry, http.MethodPost, path, owner.AccessToken, body, http.StatusBadRequest, nil)
	}
	boundary := make([]string, roomhttp.MaxLookupIDs)
	for index := range boundary {
		boundary[index] = fmt.Sprintf("%064d", index+1)
	}
	boundary[len(boundary)-1] = remotePublic
	lookup(worker, owner, boundary, []string{remotePublic})
	overLimit := `{"ids":[` + strings.Repeat(fmt.Sprintf("%q,", remotePublic), roomhttp.MaxLookupIDs) + fmt.Sprintf("%q]}", remotePublic)
	roomTestRequest(t, ctx, worker, http.MethodPost, path, owner.AccessToken, overLimit, http.StatusBadRequest, nil)

	roomTestRequest(t, ctx, entry, http.MethodDelete, "/v1/rooms/"+deleted, owner.AccessToken, "", http.StatusNoContent, nil)
	lookup(entry, owner, []string{deleted, remotePublic, deleted}, []string{remotePublic})
	lookup(worker, owner, []string{deleted}, nil)
	if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp() - INTERVAL '1 second'
		WHERE id = $1`, remote.node.ID); err != nil {
		t.Fatal(err)
	}
	lookup(entry, peer, forward, []string{localPublic})
	lookup(worker, owner, reverse, []string{localPublic, ownerPrivate})
}

func TestRoomLookupLocalVisibility(t *testing.T) {
	ctx := t.Context()
	rooms := newDirectoryTestHost(t, rand.Text())
	childMode := rooms.modes["arena"]
	childMode.Key, childMode.Parent = "side-room", "arena"
	rooms.modes[childMode.Key] = childMode
	owner := "fixture-owner"
	public := makeLookupRoom(t, ctx, rooms, owner, "arena", "", false)
	private := makeLookupRoom(t, ctx, rooms, owner, "arena", "", true)
	child := makeLookupRoom(t, ctx, rooms, owner, childMode.Key, public, false)
	closing := makeLookupRoom(t, ctx, rooms, owner, "arena", "", false)
	// A room can close in the runtime before its Rooms entry is reaped.
	if err := rooms.network.RemoveRoom(closing); err != nil {
		t.Fatal(err)
	}
	requested := []string{private, child, rand.Text(), closing, public}
	for _, test := range []struct {
		viewer string
		want   []string
	}{
		{owner, []string{private, public}},
		{"fixture-guest", []string{public}},
		{"", []string{public}},
	} {
		got, err := rooms.lookupBatch(ctx, test.viewer, requested)
		if err != nil || !slices.Equal(lookupRoomIDs(got), test.want) {
			t.Fatalf("local discovery for %q got %v, want %v: %v", test.viewer, lookupRoomIDs(got), test.want, err)
		}
	}
}

func makeLookupRoom(t *testing.T, ctx context.Context, rooms *Rooms, owner, mode, parent string, unlisted bool) string {
	t.Helper()
	room, err := rooms.createRoom(ctx, owner, roomdirectory.CreateRoom{Name: "Lookup fixture", Mode: mode, Unlisted: unlisted}, "", false, parent, "", activityAllocation{})
	if err != nil {
		t.Fatal(err)
	}
	return room.ID
}

func lookupRoomIDs(rooms []roomdirectory.RoomView) []string {
	ids := make([]string, len(rooms))
	for index, room := range rooms {
		ids[index] = room.ID
	}
	return ids
}
