package backend

import (
	"context"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresPublicRoomCursorAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	a, b, entry, worker := roomTestHostsWithWorker(t, ctx, store)
	owner := roomTestSession(t, ctx, store, Player, "game")
	viewer := roomTestSession(t, ctx, store, Player, "game")
	zone := strings.ToLower(rand.Text())
	create := func(host *Rooms, name string, hidden bool) roomdirectory.RoomView {
		t.Helper()
		room, err := host.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: name, Mode: "listing", Unlisted: hidden,
			Labels: map[string]string{"phase": "waiting", "zone": zone}}, "", false)
		if err != nil {
			t.Fatal(err)
		}
		return room
	}
	one := create(a, "Court", false)
	two := create(b, "Court", false)
	three := create(b, "草原", false)
	hidden := create(a, "A private", true)
	search := func(host *httptest.Server, token, path string, expected []string) roomdirectory.RoomSearchPage {
		t.Helper()
		var page roomdirectory.RoomSearchPage
		roomTestRequest(t, ctx, host, http.MethodGet, path, token, "", http.StatusOK, &page)
		var ids []string
		for _, room := range page.Rooms {
			ids = append(ids, room.ID)
		}
		if page.Rooms == nil || !slices.Equal(ids, expected) {
			t.Fatalf("wanted %v, got %+v", expected, page)
		}
		return page
	}
	query := "/v1/rooms/page?limit=1&mode=listing&label.phase=waiting&label.zone=" + url.QueryEscape(zone)
	tied := []string{one.ID, two.ID}
	slices.Sort(tied)
	byName := query + "&sort=name"
	first := search(entry, viewer.AccessToken, byName, tied[:1])
	if first.Next == "" {
		t.Fatal("a nonterminal name page returned no cursor")
	}
	second := search(worker, viewer.AccessToken, byName+"&after="+url.QueryEscape(first.Next), tied[1:])
	if second.Next == "" {
		t.Fatal("a tied name lost the continuation cursor")
	}
	last := search(entry, viewer.AccessToken, byName+"&after="+url.QueryEscape(second.Next), []string{three.ID})
	if last.Next != "" {
		t.Fatal("a terminal page returned a cursor")
	}

	ids := []string{one.ID, two.ID, three.ID}
	slices.Sort(ids)
	first = search(entry, viewer.AccessToken, query+"&sort=id", ids[:1])
	if first.Next == "" {
		t.Fatal("a nonterminal ID page returned no cursor")
	}
	// The anchor stores its sort key so deletion does not invalidate the cursor.
	if _, err := store.db.ExecContext(ctx, `DELETE FROM hosted_rooms WHERE id = $1`, ids[0]); err != nil {
		t.Fatal(err)
	}
	search(worker, viewer.AccessToken, strings.Replace(query, "limit=1", "limit=2", 1)+"&after="+url.QueryEscape(first.Next), ids[1:])

	ownerPage := search(entry, owner.AccessToken, byName, []string{hidden.ID})
	if ownerPage.Next == "" {
		t.Fatal("owner page returned no cursor")
	}
	for _, path := range []string{
		byName + "&after=" + url.QueryEscape(ownerPage.Next),
		byName + "&after=" + url.QueryEscape(first.Next),
		query + "&min_seats=1&after=" + url.QueryEscape(first.Next),
		query + "&sort=emptiest", query + "&offset=1", query + "&after=invalid",
	} {
		roomTestRequest(t, ctx, worker, http.MethodGet, path, viewer.AccessToken, "", http.StatusBadRequest, nil)
	}
}
