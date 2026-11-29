package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/relationships"
)

func TestPostgresPublicAccountLookupAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	_, _, entry, worker := roomTestHostsWithWorker(t, ctx, store)
	newPlayer := func() Session { return roomTestSession(t, ctx, store, Player, "game") }
	viewer, online, offline, outward, inward, banned, deleted := newPlayer(), newPlayer(), newPlayer(), newPlayer(), newPlayer(), newPlayer(), newPlayer()
	staff := roomTestSession(t, ctx, store, Moderator, "operator")
	for _, pair := range [][2]Session{{viewer, outward}, {inward, viewer}} {
		if err := store.BlockAccount(ctx, pair[0].ID, pair[1].ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Heartbeat(ctx, online.Identity); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE accounts SET banned_until = statement_timestamp() + INTERVAL '1 hour' WHERE id = $1`, banned.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE accounts SET deletion_requested_at = statement_timestamp() WHERE id = $1`, deleted.ID); err != nil {
		t.Fatal(err)
	}
	body := func(ids ...string) string {
		data, err := json.Marshal(SocialBatchInput{AccountIDs: ids})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	const path = "/v1/social/accounts/lookup"
	missing := "missing-" + rand.Text()
	var profiles []map[string]json.RawMessage
	roomTestRequest(t, ctx, worker, http.MethodPost, path, viewer.AccessToken,
		body(outward.ID, offline.ID, missing, online.ID, offline.ID, viewer.ID, inward.ID, banned.ID, deleted.ID, staff.ID), http.StatusOK, &profiles)
	want := []struct{ id, online string }{{offline.ID, "false"}, {online.ID, "true"}, {viewer.ID, "false"}}
	if len(profiles) != len(want) {
		t.Fatalf("unexpected visible accounts: %v", profiles)
	}
	for index, profile := range profiles {
		if len(profile) != 3 || string(profile["id"]) != fmt.Sprintf("%q", want[index].id) ||
			string(profile["online"]) != want[index].online || string(profile["display_name"]) != `"Listing fixture"` {
			t.Fatalf("unexpected public projection at %d: %v", index, profile)
		}
	}
	roomTestRequest(t, ctx, entry, http.MethodPost, path, outward.AccessToken, body(viewer.ID, missing), http.StatusOK, &profiles)
	if profiles == nil || len(profiles) != 0 {
		t.Fatalf("hidden and missing accounts should yield an empty array: %v", profiles)
	}
	boundary := strings.Split(strings.Repeat(online.ID+",", relationships.MaxBatchTargets)+online.ID, ",")
	roomTestRequest(t, ctx, entry, http.MethodPost, path, viewer.AccessToken, body(boundary[:relationships.MaxBatchTargets]...), http.StatusOK, &profiles)
	if len(profiles) != 1 {
		t.Fatalf("lookup limit failed to coalesce duplicates: %v", profiles)
	}
	for _, input := range []string{body(), body(online.ID, "invalid id"), body(boundary...), `{"account_ids":["ok"],"email":"some@example.test"}`} {
		roomTestRequest(t, ctx, worker, http.MethodPost, path, viewer.AccessToken, input, http.StatusBadRequest, nil)
	}
	roomTestRequest(t, ctx, worker, http.MethodPost, path, "", body(viewer.ID), http.StatusUnauthorized, nil)
	roomTestRequest(t, ctx, worker, http.MethodPost, path, staff.AccessToken, body(viewer.ID), http.StatusForbidden, nil)
}

func TestPostgresSocialRelationDirectory(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	_, _, entry, worker := roomTestHostsWithWorker(t, ctx, store)
	newPlayer := func() Session { return roomTestSession(t, ctx, store, Player, "game") }
	viewer, first, second := newPlayer(), newPlayer(), newPlayer()
	incoming, outgoing, blocked := newPlayer(), newPlayer(), newPlayer()
	for _, player := range []Session{first, second, incoming, outgoing, blocked} {
		if err := store.Heartbeat(ctx, player.Identity); err != nil {
			t.Fatal(err)
		}
	}
	for _, friend := range []Session{first, second} {
		if err := store.RequestFriend(ctx, viewer.ID, friend.ID); err != nil {
			t.Fatal(err)
		}
		if err := store.AcceptFriend(ctx, friend.ID, viewer.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.RequestFriend(ctx, incoming.ID, viewer.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.RequestFriend(ctx, viewer.ID, outgoing.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.BlockAccount(ctx, viewer.ID, blocked.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.BlockAccount(ctx, incoming.ID, blocked.ID); err != nil {
		t.Fatal(err)
	}
	const relations = "/v1/social/relations"
	wantFriends := []string{first.ID, second.ID}
	slices.Sort(wantFriends)
	var firstPage SocialRelationPage
	roomTestRequest(t, ctx, entry, http.MethodGet, relations+"?state=friend&limit=1", viewer.AccessToken, "", http.StatusOK, &firstPage)
	if len(firstPage.Relations) != 1 || firstPage.NextCursor == "" {
		t.Fatalf("first friend page = %+v", firstPage)
	}
	assertSocialRelation(t, firstPage.Relations[0], wantFriends[0], "friend", true, false)
	for _, step := range []struct {
		path, token string
		status      int
	}{
		{relations, viewer.AccessToken, http.StatusBadRequest},
		{relations + "?state=any", viewer.AccessToken, http.StatusBadRequest},
		{relations + "?state=friend&state=blocked", viewer.AccessToken, http.StatusBadRequest},
		{relations + "?state=friend&limit=101", viewer.AccessToken, http.StatusBadRequest},
		{relations + "?state=friend&extra=true", viewer.AccessToken, http.StatusBadRequest},
		{relations + "?state=incoming&after=" + firstPage.NextCursor, viewer.AccessToken, http.StatusBadRequest},
		{relations + "?state=friend&after=" + firstPage.NextCursor, incoming.AccessToken, http.StatusBadRequest},
		{relations + "?state=friend", "", http.StatusUnauthorized},
	} {
		roomTestRequest(t, ctx, worker, http.MethodGet, step.path, step.token, "", step.status, nil)
	}
	// An intervening removal does not shift the page boundary.
	roomTestRequest(t, ctx, worker, http.MethodDelete, "/v1/social/friends/"+wantFriends[0], viewer.AccessToken, "", http.StatusNoContent, nil)
	var secondPage SocialRelationPage
	roomTestRequest(t, ctx, worker, http.MethodGet, relations+"?state=friend&limit=1&after="+firstPage.NextCursor, viewer.AccessToken, "", http.StatusOK, &secondPage)
	if len(secondPage.Relations) != 1 || secondPage.NextCursor != "" {
		t.Fatalf("second friend page = %+v", secondPage)
	}
	assertSocialRelation(t, secondPage.Relations[0], wantFriends[1], "friend", true, false)
	for _, pair := range []struct{ state, target string }{
		{"incoming", incoming.ID}, {"outgoing", outgoing.ID}, {"blocked", blocked.ID},
	} {
		var page SocialRelationPage
		roomTestRequest(t, ctx, worker, http.MethodGet, relations+"?state="+pair.state, viewer.AccessToken, "", http.StatusOK, &page)
		if len(page.Relations) != 1 || page.NextCursor != "" {
			t.Fatalf("%s page = %+v", pair.state, page)
		}
		assertSocialRelation(t, page.Relations[0], pair.target, pair.state, false, pair.state != "blocked")
	}
	var blockedSide SocialRelationPage
	roomTestRequest(t, ctx, entry, http.MethodGet, relations+"?state=blocked", blocked.AccessToken, "", http.StatusOK, &blockedSide)
	if blockedSide.Relations == nil || len(blockedSide.Relations) != 0 || blockedSide.NextCursor != "" {
		t.Fatalf("incoming blocks were visible: %+v", blockedSide)
	}

	// Incoming requests are not bounded by the per-sender cap. Traverse past
	// the old fixed list's 100-entry cutoff without losing or duplicating a row.
	prefix := "social-" + rand.Text() + "-"
	const inboundCount = 145
	if _, err := store.db.ExecContext(ctx, `WITH new_accounts AS (
		INSERT INTO accounts (id, email, display_name, password_hash)
		SELECT seed.id, seed.id || '@example.test', 'Page fixture', '\x'::bytea
		FROM (SELECT $1::text || lpad(n::text, 3, '0') AS id FROM generate_series(1, $3::int) n) seed
		RETURNING id
	)
	INSERT INTO friend_requests (id, sender_id, target_id) SELECT id, id, $2 FROM new_accounts`, prefix, viewer.ID, inboundCount); err != nil {
		t.Fatal(err)
	}
	allIncoming := make([]string, 0, inboundCount+1)
	for path := relations + "?state=incoming"; ; {
		var page SocialRelationPage
		roomTestRequest(t, ctx, worker, http.MethodGet, path, viewer.AccessToken, "", http.StatusOK, &page)
		for _, relation := range page.Relations {
			allIncoming = append(allIncoming, relation.Account.ID)
		}
		if page.NextCursor == "" {
			break
		}
		if len(page.Relations) != 32 || len(allIncoming) > inboundCount {
			t.Fatalf("unexpected intermediate page at %d results: %+v", len(allIncoming), page)
		}
		path = relations + "?state=incoming&after=" + page.NextCursor
	}
	wantIncoming := []string{incoming.ID}
	for n := 1; n <= inboundCount; n++ {
		wantIncoming = append(wantIncoming, fmt.Sprintf("%s%03d", prefix, n))
	}
	slices.Sort(wantIncoming)
	if !slices.Equal(allIncoming, wantIncoming) {
		t.Fatalf("large incoming list = %v; want %v", allIncoming, wantIncoming)
	}
}

func assertSocialRelation(t *testing.T, relation SocialRelation, account, state string, online, pending bool) {
	t.Helper()
	if relation.Account.ID != account || relation.State != state || relation.Account.Online != online || relation.CreatedAt.IsZero() ||
		(relation.RequestID != "") != pending {
		t.Fatalf("relation = %+v; want account %s in %s, online=%v, pending=%v", relation, account, state, online, pending)
	}
}

func TestPostgresSocialFriendSuggestions(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	_, _, entry, worker := roomTestHostsWithWorker(t, ctx, store)
	newPlayer := func() Session { return roomTestSession(t, ctx, store, Player, "game") }
	viewer, directFirst, directSecond := newPlayer(), newPlayer(), newPlayer()
	doublyLinked, singlyLinked, blockedByViewer, blockedViewer := newPlayer(), newPlayer(), newPlayer(), newPlayer()
	incoming, outgoing, banned, isolated := newPlayer(), newPlayer(), newPlayer(), newPlayer()
	connect := func(left, right Session) {
		t.Helper()
		if err := store.RequestFriend(ctx, left.ID, right.ID); err != nil {
			t.Fatal(err)
		}
		if err := store.AcceptFriend(ctx, right.ID, left.ID); err != nil {
			t.Fatal(err)
		}
	}
	connect(viewer, directFirst)
	connect(viewer, directSecond)
	connect(directFirst, directSecond)
	connect(directFirst, doublyLinked)
	connect(directSecond, doublyLinked)
	for _, peer := range []Session{singlyLinked, blockedByViewer, blockedViewer, incoming, outgoing, banned} {
		connect(directFirst, peer)
	}
	if err := store.BlockAccount(ctx, viewer.ID, blockedByViewer.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.BlockAccount(ctx, blockedViewer.ID, viewer.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.RequestFriend(ctx, incoming.ID, viewer.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.RequestFriend(ctx, viewer.ID, outgoing.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Heartbeat(ctx, doublyLinked.Identity); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE accounts SET banned_until = statement_timestamp() + INTERVAL '1 hour' WHERE id = $1`, banned.ID); err != nil {
		t.Fatal(err)
	}
	const suggestions = "/v1/social/friends/suggestions"
	want := []string{doublyLinked.ID, singlyLinked.ID}
	slices.Sort(want)
	var first FriendSuggestionPage
	roomTestRequest(t, ctx, entry, http.MethodGet, suggestions+"?limit=1", viewer.AccessToken, "", http.StatusOK, &first)
	if len(first.Suggestions) != 1 || first.Suggestions[0].ID != want[0] || first.Suggestions[0].Online || first.NextCursor == "" {
		t.Fatalf("first suggestion page = %+v", first)
	}
	var second struct {
		Suggestions []map[string]json.RawMessage `json:"suggestions"`
		NextCursor  string                       `json:"next_cursor"`
	}
	roomTestRequest(t, ctx, worker, http.MethodGet, suggestions+"?limit=1&after="+first.NextCursor, viewer.AccessToken, "", http.StatusOK, &second)
	if len(second.Suggestions) != 1 || second.NextCursor != "" {
		t.Fatalf("second suggestion page = %+v", second)
	}
	if got := second.Suggestions[0]; len(got) != 3 || string(got["id"]) != `"`+want[1]+`"` || string(got["online"]) != "false" || got["display_name"] == nil {
		t.Fatalf("unexpected suggestion projection: %v", got)
	}
	roomTestRequest(t, ctx, worker, http.MethodGet, suggestions+"?after="+first.NextCursor, directFirst.AccessToken, "", http.StatusBadRequest, nil)
	var empty FriendSuggestionPage
	roomTestRequest(t, ctx, worker, http.MethodGet, suggestions, isolated.AccessToken, "", http.StatusOK, &empty)
	if empty.Suggestions == nil || len(empty.Suggestions) != 0 || empty.NextCursor != "" {
		t.Fatalf("empty suggestion page = %+v", empty)
	}
	roomTestRequest(t, ctx, worker, http.MethodPost, "/v1/social/friends/"+want[1]+"/request", viewer.AccessToken, "", http.StatusNoContent, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, suggestions, viewer.AccessToken, "", http.StatusOK, &empty)
	if len(empty.Suggestions) != 1 || empty.Suggestions[0].ID != want[0] || empty.NextCursor != "" {
		t.Fatalf("suggestion after sending a request = %+v", empty)
	}
}
