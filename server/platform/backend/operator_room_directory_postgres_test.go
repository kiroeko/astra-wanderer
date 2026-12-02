package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

const operatorRoomsPath = "/v1/admin/rooms"

func operatorTestChildMode() Mode {
	return Mode{Key: "inner-listing", Parent: "listing", Name: "Inner listing", Labels: []string{"phase"}, Options: netcode.RoomOptions{
		Config: netcode.DefaultRoomConfig(), NewWorld: func([]byte) (netcode.World, error) { return idleWorld{}, nil },
	}}
}

func TestPostgresOperatorRoomDirectoryAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	first, second, entry, worker := roomTestHostsWithWorker(t, ctx, store, operatorTestChildMode())
	owner := roomTestSession(t, ctx, store, Player, "game")
	visitor := roomTestSession(t, ctx, store, Player, "game")
	reader := roomTestSession(t, ctx, store, Moderator, "operator")
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	denied := roomTestSession(t, ctx, store, Operator, "operator")
	key := "no-rooms-" + strings.ToLower(rand.Text())
	roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/admin/acl/templates", admin.AccessToken,
		fmt.Sprintf(`{"key":%q,"name":"No room access","permissions":["storage.read"]}`, key), http.StatusCreated, nil)
	roomTestRequest(t, ctx, worker, http.MethodPatch, "/v1/admin/accounts/"+denied.ID+"/access", admin.AccessToken,
		fmt.Sprintf(`{"previous":"","template":%q}`, key), http.StatusNoContent, nil)
	zone := strings.ToLower(rand.Text())
	create := func(rooms *Rooms, unlisted bool) roomdirectory.RoomView {
		t.Helper()
		view, err := rooms.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Liminal Boundary", Mode: "listing", Unlisted: unlisted,
			Labels: map[string]string{"phase": "waiting", "zone": zone}}, "", false)
		if err != nil {
			t.Fatal(err)
		}
		return view
	}
	public, hidden := create(second, false), create(first, true)
	child, err := second.createRoom(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Inner Boundary", Mode: "inner-listing", Unlisted: true,
		Labels: map[string]string{"phase": "waiting"}}, "", false, public.ID, "", activityAllocation{})
	if err != nil {
		t.Fatal(err)
	}
	detailPath := operatorRoomsPath + "/" + public.ID
	for _, path := range []string{operatorRoomsPath, detailPath} {
		roomTestRequest(t, ctx, entry, http.MethodGet, path, owner.AccessToken, "", http.StatusForbidden, nil)
		roomTestRequest(t, ctx, entry, http.MethodGet, path, denied.AccessToken, "", http.StatusForbidden, nil)
		roomTestRequest(t, ctx, entry, http.MethodGet, path, "", "", http.StatusUnauthorized, nil)
	}
	roomTestRequest(t, ctx, entry, http.MethodGet, detailPath+"/inspect?state=1&epoch=1", reader.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, detailPath+"/inspect", reader.AccessToken, "", http.StatusOK, nil)

	var page roomdirectory.RoomDirectoryPage
	list := func(query string, expected ...string) []roomdirectory.RoomDirectoryEntry {
		t.Helper()
		roomTestRequest(t, ctx, entry, http.MethodGet, operatorRoomsPath+"?"+query, reader.AccessToken, "", http.StatusOK, &page)
		actual := make([]string, 0, len(page.Rooms))
		for _, room := range page.Rooms {
			actual = append(actual, room.ID)
		}
		slices.Sort(expected)
		if !slices.Equal(actual, expected) || page.Rooms == nil {
			t.Fatalf("%s returned %v, expected %v", query, actual, expected)
		}
		return page.Rooms
	}
	common := "label.zone=" + zone
	full := list(common, public.ID, hidden.ID)
	if slices.ContainsFunc(full, func(view roomdirectory.RoomDirectoryEntry) bool { return view.Listed == view.Unlisted }) {
		t.Fatalf("listing status wrong: %+v", full)
	}
	list(common+"&visibility=unlisted", hidden.ID)
	list(common+"&visibility=public", public.ID)
	list("visibility=child&mode=inner-listing&node="+second.node.ID+"&id="+child.ID+"&label.phase=waiting", child.ID)
	if page.Rooms[0].Parent != public.ID || page.Rooms[0].Listed {
		t.Fatalf("wrong child summary: %+v", page.Rooms[0])
	}
	var wirePage struct{ Rooms []map[string]json.RawMessage }
	roomTestRequest(t, ctx, entry, http.MethodGet, operatorRoomsPath+"?id="+hidden.ID, reader.AccessToken, "", http.StatusOK, &wirePage)
	if len(wirePage.Rooms) != 1 || wirePage.Rooms[0]["members"] != nil || wirePage.Rooms[0]["metrics"] != nil || wirePage.Rooms[0]["state"] != nil ||
		strings.Contains(string(wirePage.Rooms[0]["node"]), "http") || strings.Contains(string(wirePage.Rooms[0]["node"]), "udp") {
		t.Fatalf("directory returned a room detail or routing address: %+v", wirePage)
	}

	expected := []string{public.ID, hidden.ID}
	slices.Sort(expected)
	roomTestRequest(t, ctx, entry, http.MethodGet, operatorRoomsPath+"?"+common+"&label.phase=waiting&limit=1", reader.AccessToken, "", http.StatusOK, &page)
	if len(page.Rooms) != 1 || page.Rooms[0].ID != expected[0] || page.Next == "" {
		t.Fatalf("wrong first result: %+v", page)
	}
	next := page.Next
	roomTestRequest(t, ctx, worker, http.MethodGet, operatorRoomsPath+"?label.phase=waiting&"+common+"&limit=1&after="+url.QueryEscape(next),
		reader.AccessToken, "", http.StatusOK, &page)
	if len(page.Rooms) != 1 || page.Rooms[0].ID != expected[1] {
		t.Fatalf("wrong second result: %+v", page)
	}
	for _, invalid := range []string{
		"after=broken", common + "&after=" + url.QueryEscape(next), "limit=101", "limit=01", "node=a&node=b", "offset=0", "min_connected=2&max_connected=1",
		"min_connected=65", "max_connected=-1", "visibility=unknown", "label.Phase=waiting", "label.phase=a&label.phase=b",
		"label.a=1&label.b=2&label.c=3&label.d=4&label.e=5&label.f=6&label.g=7&label.h=8&label.i=9",
	} {
		roomTestRequest(t, ctx, entry, http.MethodGet, operatorRoomsPath+"?"+invalid, reader.AccessToken, "", http.StatusBadRequest, nil)
	}

	character, err := store.CreateCharacter(ctx, owner.ID, "Reserved for inspection", "fixture", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/rooms/"+public.ID+"/reservations", owner.AccessToken,
		fmt.Sprintf(`{"character_id":%q}`, character.ID), http.StatusCreated, nil)
	var detail operatorRoomDetails
	roomTestRequest(t, ctx, entry, http.MethodGet, detailPath, reader.AccessToken, "", http.StatusOK, &detail)
	if detail.ID != public.ID || detail.Node.ID != second.node.ID || len(detail.Members) != 1 ||
		detail.Members[0].Principal != character.ID || detail.Reserved != 1 {
		t.Fatalf("cross-host detail did not observe authority members: %+v", detail)
	}
	var childDetail operatorRoomDetails
	roomTestRequest(t, ctx, entry, http.MethodGet, operatorRoomsPath+"/"+child.ID, reader.AccessToken, "", http.StatusOK, &childDetail)
	if childDetail.ParentRoom != public.ID {
		t.Fatalf("child did not expose its parent in operator detail: %+v", childDetail)
	}
	execAccountPurgeFixture(t, store, `UPDATE hosted_rooms SET snapshot = snapshot || '{"connected":2,"reconnecting":1}'::jsonb WHERE id=$1`, public.ID)
	filtered := common + "&label.phase=waiting&mode=listing&name=LIMINAL&min_connected=2&max_connected=2&node=" + second.node.ID
	room := list(filtered, public.ID)[0]
	if room.Connected != 2 || room.Reconnecting != 1 {
		t.Fatalf("mixed live counts in directory: %+v", room)
	}
	roomTestRequest(t, ctx, entry, http.MethodGet, detailPath, reader.AccessToken, "", http.StatusOK, &detail)
	if detail.Connected != 0 || detail.Reconnecting != 0 || detail.Reserved != 1 {
		t.Fatalf("detail returned persisted occupancy instead of authoritative occupancy: %+v", detail)
	}
	roomTestRequest(t, ctx, worker, http.MethodPatch, detailPath+"/listing", admin.AccessToken, fmt.Sprintf(`{"labels":{"phase":"running","zone":%q}}`, zone),
		http.StatusOK, nil, rand.Text())
	list(filtered)
	list(strings.Replace(filtered, "waiting", "running", 1), public.ID)
	execAccountPurgeFixture(t, store, "DELETE FROM room_listings WHERE room_id=$1", public.ID)
	if list("id="+public.ID+"&visibility=public", public.ID)[0].Listed {
		t.Fatal("operator view hid an authority or falsely reported player discoverability")
	}
	var playerRooms []roomdirectory.RoomView
	roomTestRequest(t, ctx, entry, http.MethodGet, "/v1/rooms?mode=listing&"+common, visitor.AccessToken, "", http.StatusOK, &playerRooms)
	if len(playerRooms) != 0 {
		t.Fatalf("player directory exposed hidden or unpublished records: %+v", playerRooms)
	}
	if err := second.refreshOccupancy(ctx); err != nil {
		t.Fatal(err)
	}
	if !list("id="+public.ID, public.ID)[0].Listed {
		t.Fatal("same room did not regain the player projection")
	}
	roomTestRequest(t, ctx, worker, http.MethodPost, "/v1/admin/node/drain", admin.AccessToken, "", http.StatusNoContent, nil)
	if view := list("id="+public.ID, public.ID)[0]; !view.Draining || view.Accepting {
		t.Fatalf("drain hid a room or showed open seats: %+v", view)
	}
	worker.Close()
	list("node="+second.node.ID+"&id="+public.ID, public.ID)
	roomTestRequest(t, ctx, entry, http.MethodGet, detailPath, reader.AccessToken, "", http.StatusServiceUnavailable, nil)
	execAccountPurgeFixture(t, store, "UPDATE room_hosts SET lease_until=clock_timestamp() WHERE id=$1", second.node.ID)
	list("node=" + second.node.ID)
	roomTestRequest(t, ctx, entry, http.MethodGet, detailPath, reader.AccessToken, "", http.StatusNotFound, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, detailPath+"/inspect", reader.AccessToken, "", http.StatusNotFound, nil)
}

func TestPostgresOperatorRoomDirectoryScale(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	owner := roomTestSession(t, ctx, store, Player, "game")
	peer := roomTestSession(t, ctx, store, Player, "game")
	fixture := seedDirectoryScale(t, ctx, store, 10000, owner.ID, peer.ID)
	var counter occupancyQueryCounter
	config := store.livePublisherConfig.Copy()
	config.Tracer = &counter
	db := stdlib.OpenDB(*config)
	defer db.Close()
	projection := roomdirectory.New(db)
	two, four := 2, 4
	for _, scenario := range []struct {
		name   string
		filter roomdirectory.RoomDirectoryQuery
	}{
		{"deep-all", roomdirectory.RoomDirectoryQuery{Mode: fixture.mode}},
		{"deep-labels", roomdirectory.RoomDirectoryQuery{Visibility: roomdirectory.RoomDirectoryPublic, Labels: map[string]string{"phase": "rare", "zone": "east"},
			MinConnected: &two, MaxConnected: &four}},
		{"deep-node", roomdirectory.RoomDirectoryQuery{Node: fixture.rooms[0].Node.ID}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			var expected []string
			selection, err := roomdirectory.Prepare(scenario.filter)
			if err != nil {
				t.Fatal(err)
			}
			matches := selection.LocalMatcher()
			for _, room := range fixture.rooms {
				if !fixture.expired[room.Node.ID] && matches(room) {
					expected = append(expected, room.ID)
				}
			}
			start := len(expected) / 2
			const limit = 20
			if start < 1 {
				t.Fatal("scale fixture has insufficient matching rooms")
			}
			scenario.filter.After, scenario.filter.Limit = selection.Cursor(expected[start-1]), limit
			selection, err = roomdirectory.Prepare(scenario.filter)
			if err != nil {
				t.Fatal(err)
			}
			counter.reset()
			page, err := projection.Query(ctx, selection)
			if err != nil {
				t.Fatal(err)
			}
			if calls, _ := counter.measured(); calls != 1 {
				t.Fatalf("directory SQL work scaled with result rows: %d statements", calls)
			}
			var actual []string
			for _, room := range page.Rooms {
				actual = append(actual, room.ID)
			}
			end := min(start+limit, len(expected))
			if !slices.Equal(actual, expected[start:end]) || (page.Next != "") != (end < len(expected)) {
				t.Fatalf("deep page got %v, want %v", actual, expected[start:end])
			}
			statement, args := selection.Statement()
			var raw []byte
			if err := store.db.QueryRowContext(ctx, `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) `+statement, args...).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			logOperatorRoomPlan(t, raw)
		})
	}
}

func logOperatorRoomPlan(t *testing.T, raw []byte) {
	t.Helper()
	type planNode struct {
		Index   string     `json:"Index Name"`
		Buffers int        `json:"Shared Hit Blocks"`
		Plans   []planNode `json:"Plans"`
	}
	var plans []struct {
		Plan planNode
		Time float64 `json:"Execution Time"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("invalid statement plan: %s (%v)", raw, err)
	}
	var indexes []string
	var visit func(planNode)
	visit = func(node planNode) {
		if node.Index != "" && !slices.Contains(indexes, node.Index) {
			indexes = append(indexes, node.Index)
		}
		for _, child := range node.Plans {
			visit(child)
		}
	}
	visit(plans[0].Plan)
	t.Logf("10k-room deep page: %.3f ms execution, %d buffer hits, indexes %v", plans[0].Time, plans[0].Plan.Buffers, indexes)
}

func TestOperatorRoomDirectoryStandalone(t *testing.T) {
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true
	network, err := netcode.NewServer(idleTransport{}, config)
	if err != nil {
		t.Fatal(err)
	}
	defer network.Close()
	mode := Mode{Key: "listing", Name: "Listing", Labels: []string{"phase"}, Options: netcode.RoomOptions{
		Config: netcode.DefaultRoomConfig(), NewWorld: func([]byte) (netcode.World, error) { return idleWorld{}, nil },
	}}
	rooms, err := NewRooms(network, roomdirectory.Node{ID: "standalone", API: "http://127.0.0.1:7080", UDP: "127.0.0.1:7000"},
		[]Mode{mode, operatorTestChildMode()})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	parent, err := rooms.Create(ctx, "owner", roomdirectory.CreateRoom{Name: "Standalone hidden", Mode: mode.Key, Unlisted: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	child, err := rooms.createRoom(ctx, "owner", roomdirectory.CreateRoom{Name: "Standalone child", Mode: "inner-listing", Unlisted: true,
		Labels: map[string]string{"phase": "waiting"}}, "", false, parent.ID, "", activityAllocation{})
	if err != nil {
		t.Fatal(err)
	}
	filter := roomdirectory.RoomDirectoryQuery{Node: "standalone", Visibility: roomdirectory.RoomDirectoryChild, Labels: map[string]string{"phase": "waiting"}, Limit: 1}
	page, err := rooms.SearchClusterRooms(ctx, filter)
	if err != nil || len(page.Rooms) != 1 || page.Rooms[0].ID != child.ID || page.Rooms[0].Parent != parent.ID || page.Rooms[0].Listed {
		t.Fatalf("unexpected standalone child page: %+v %v", page, err)
	}
	detail, err := rooms.operatorRoomDetails(child.ID)
	if err != nil || detail.ID != child.ID || detail.ParentRoom != parent.ID {
		t.Fatalf("unexpected standalone detail: %+v %v", detail, err)
	}
	if err := rooms.Close(ctx, child.ID, "owner", false); err != nil {
		t.Fatal(err)
	}
	if room, err := rooms.GetClusterRoom(ctx, parent.ID); err != nil || room.ID != parent.ID || room.Node.ID != "standalone" {
		t.Fatalf("unexpected standalone exact lookup: %+v %v", room, err)
	}
	if _, err := rooms.GetClusterRoom(ctx, child.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("closed child remained in standalone lookup: %v", err)
	}
	page, err = rooms.SearchClusterRooms(ctx, filter)
	if err != nil || len(page.Rooms) != 0 || page.Rooms == nil {
		t.Fatalf("closed child remained in standalone directory: %+v %v", page, err)
	}
}
