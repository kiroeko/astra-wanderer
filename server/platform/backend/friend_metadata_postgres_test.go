package backend

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/relationships"
)

func TestPostgresFriendMetadataIsPrivateAndKeepsPagination(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	_, _, entry, worker := roomTestHostsWithWorker(t, ctx, store)
	owner := roomTestSession(t, ctx, store, Player, "game")
	peer := roomTestSession(t, ctx, store, Player, "game")
	second := roomTestSession(t, ctx, store, Player, "game")
	pending := roomTestSession(t, ctx, store, Player, "game")
	operator := roomTestSession(t, ctx, store, Operator, "operator")
	for _, account := range []string{peer.ID, second.ID, pending.ID} {
		if err := store.RequestFriend(ctx, owner.ID, account); err != nil {
			t.Fatal(err)
		}
	}
	for _, account := range []string{peer.ID, second.ID} {
		if err := store.AcceptFriend(ctx, account, owner.ID); err != nil {
			t.Fatal(err)
		}
	}

	const relations = "/v1/social/relations?state="
	read := func(host *httptest.Server, session Session, suffix string) SocialRelationPage {
		t.Helper()
		var result SocialRelationPage
		roomTestRequest(t, ctx, host, http.MethodGet, relations+suffix, session.AccessToken, "", http.StatusOK, &result)
		return result
	}
	put := func(host *httptest.Server, session Session, friend, body string, status int) {
		t.Helper()
		roomTestRequest(t, ctx, host, http.MethodPut, "/v1/social/friends/"+friend+"/metadata", session.AccessToken, body, status, nil)
	}
	firstPage := read(entry, owner, "friend&limit=1")
	if len(firstPage.Relations) != 1 || firstPage.NextCursor == "" {
		t.Fatal("expected two friendships over a paginated query")
	}
	assertFriendMetadata(t, firstPage.Relations[0].Metadata, nil)

	put(entry, owner, peer.ID, `{"metadata":{"alias":"owner-private","sequence":9007199254740993,"discard":true}}`, http.StatusNoContent)
	put(worker, peer, owner.ID, `{"metadata":{"alias":"peer-private"}}`, http.StatusNoContent)
	put(worker, owner, second.ID, `{"metadata":{"alias":"other-friend"}}`, http.StatusNoContent)
	for range 2 {
		put(worker, owner, peer.ID, `{"metadata":{"alias":"owner-private","sequence":9007199254740993}}`, http.StatusNoContent)
	}
	put(entry, owner, pending.ID, `{"metadata":{"alias":"pending"}}`, http.StatusNotFound)
	put(worker, pending, owner.ID, `{"metadata":{}}`, http.StatusNotFound)
	put(worker, owner, owner.ID, `{"metadata":{}}`, http.StatusBadRequest)
	put(worker, Session{}, owner.ID, `{"metadata":{}}`, http.StatusUnauthorized)
	for _, invalid := range []string{
		`{}`, `{"metadata":null}`, `{"metadata":[]}`, `{"metadata":"text"}`, `{"metadata":{"value":"\u0000"}}`,
		`{"metadata":{"value":1e5000}}`, `{"metadata":{"value":"` + strings.Repeat("x", relationships.MaxFriendMetadataBytes) + `"}}`,
		`{"metadata":{"nested":` + strings.Repeat("[", relationships.MaxFriendMetadataDepth) + `0` + strings.Repeat("]", relationships.MaxFriendMetadataDepth) + `}}`,
	} {
		put(entry, owner, peer.ID, invalid, http.StatusBadRequest)
	}

	expected := map[string]map[string]string{
		peer.ID:   {"alias": `"owner-private"`, "sequence": "9007199254740993"},
		second.ID: {"alias": `"other-friend"`},
	}
	sortedFriends := []string{peer.ID, second.ID}
	slices.Sort(sortedFriends)
	updatedFirst := read(worker, owner, "friend&limit=1")
	if len(updatedFirst.Relations) != 1 || updatedFirst.Relations[0].Account.ID != sortedFriends[0] ||
		updatedFirst.NextCursor != firstPage.NextCursor ||
		!updatedFirst.Relations[0].CreatedAt.Equal(firstPage.Relations[0].CreatedAt) {
		t.Fatal("updating metadata changed the friendship date, sort key, or cursor")
	}
	updatedSecond := read(entry, owner, "friend&limit=1&after="+firstPage.NextCursor)
	if len(updatedSecond.Relations) != 1 || updatedSecond.Relations[0].Account.ID != sortedFriends[1] || updatedSecond.NextCursor != "" {
		t.Fatal("the original cursor did not continue to the second friendship")
	}
	for _, item := range []SocialRelation{updatedFirst.Relations[0], updatedSecond.Relations[0]} {
		assertFriendMetadata(t, item.Metadata, expected[item.Account.ID])
	}
	reverse := read(entry, peer, "friend").Relations
	if len(reverse) != 1 || reverse[0].Account.ID != owner.ID {
		t.Fatal("reverse relationship was missing")
	}
	assertFriendMetadata(t, reverse[0].Metadata, map[string]string{"alias": `"peer-private"`})
	for _, check := range []struct {
		session Session
		state   string
	}{{owner, "outgoing"}, {pending, "incoming"}} {
		items := read(worker, check.session, check.state).Relations
		if len(items) != 1 || len(items[0].Metadata) != 0 {
			t.Fatal("pending relationship exposed a metadata field")
		}
	}

	for _, check := range []struct {
		session Session
		path    string
	}{
		{owner, "/v1/social/friends"},
		{owner, "/v1/social/friends/suggestions"},
		{operator, "/v1/admin/accounts/" + owner.ID + "/relations?state=friend"},
	} {
		var output json.RawMessage
		roomTestRequest(t, ctx, worker, http.MethodGet, check.path, check.session.AccessToken, "", http.StatusOK, &output)
		if strings.Contains(string(output), `"metadata"`) || strings.Contains(string(output), "private") {
			t.Fatalf("private metadata was exposed by %s", check.path)
		}
	}
	for _, check := range []struct {
		account, target string
		expected        map[string]string
	}{{owner.ID, peer.ID, expected[peer.ID]}, {peer.ID, owner.ID, map[string]string{"alias": `"peer-private"`}}} {
		export, err := store.ExportAccount(ctx, check.account, nil)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, row := range export.Friends {
			var relation struct {
				Account  string          `json:"account_id"`
				Metadata json.RawMessage `json:"metadata"`
			}
			if err := json.Unmarshal(row, &relation); err != nil {
				t.Fatal(err)
			}
			if relation.Account == check.target {
				found = true
				assertFriendMetadata(t, relation.Metadata, check.expected)
			}
		}
		if !found {
			t.Fatal("missing friend record in account archive")
		}
	}

	put(entry, peer, owner.ID, `{"metadata":{}}`, http.StatusNoContent)
	assertFriendMetadata(t, read(worker, peer, "friend").Relations[0].Metadata, nil)
	assertFriendMetadata(t, read(worker, owner, "friend").Relations[slices.Index(sortedFriends, peer.ID)].Metadata, expected[peer.ID])
}

func TestPostgresFriendMetadataCannotSurviveRelationshipRemoval(t *testing.T) {
	store, alternate := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for _, block := range []bool{false, true} {
		owner := roomTestSession(t, ctx, store, Player, "game")
		peer := roomTestSession(t, ctx, store, Player, "game")
		befriend := func() {
			t.Helper()
			if err := store.RequestFriend(ctx, owner.ID, peer.ID); err != nil {
				t.Fatal(err)
			}
			if err := alternate.AcceptFriend(ctx, peer.ID, owner.ID); err != nil {
				t.Fatal(err)
			}
		}
		befriend()
		for _, pair := range [][2]string{{owner.ID, peer.ID}, {peer.ID, owner.ID}} {
			if err := store.SetFriendMetadata(ctx, pair[0], pair[1], json.RawMessage(`{"before":true}`)); err != nil {
				t.Fatal(err)
			}
		}
		ready, started := make(chan error, 1), make(chan struct{})
		go func() {
			<-started
			ready <- store.SetFriendMetadata(ctx, owner.ID, peer.ID, json.RawMessage(`{"competing":true}`))
		}()
		close(started)
		change := alternate.RemoveFriends
		if block {
			change = alternate.BlockAccounts
		}
		if err := change(ctx, peer.ID, []string{owner.ID}); err != nil {
			t.Fatal(err)
		}
		if err := <-ready; err != nil && !errors.Is(err, ErrNotFound) {
			t.Fatalf("metadata write failed during a relationship transition: %v", err)
		}
		if err := store.SetFriendMetadata(ctx, owner.ID, peer.ID, json.RawMessage(`{}`)); !errors.Is(err, ErrNotFound) {
			t.Fatalf("deleted friendship could still receive metadata: %v", err)
		}
		page, err := store.SocialRelations(ctx, owner.ID, "friend", "", 1)
		if err != nil || len(page.Relations) != 0 {
			t.Fatalf("deleted friendship is still visible: %v", err)
		}
		if block {
			page, err := store.SocialRelations(ctx, peer.ID, "blocked", "", 1)
			if err != nil || len(page.Relations) != 1 || len(page.Relations[0].Metadata) != 0 {
				t.Fatalf("blocked row retained private metadata: %v", err)
			}
			if err := store.UnblockAccount(ctx, peer.ID, owner.ID); err != nil {
				t.Fatal(err)
			}
		}
		befriend()
		for _, user := range []string{owner.ID, peer.ID} {
			page, err := alternate.SocialRelations(ctx, user, "friend", "", 1)
			if err != nil || len(page.Relations) != 1 {
				t.Fatalf("could not read the current friendship: %v", err)
			}
			assertFriendMetadata(t, page.Relations[0].Metadata, nil)
		}
	}
}

func assertFriendMetadata(t *testing.T, encoded json.RawMessage, expected map[string]string) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil || fields == nil {
		t.Fatalf("friend metadata should be a JSON object: %v", err)
	}
	actual := make(map[string]string, len(fields))
	for key, value := range fields {
		actual[key] = string(value)
	}
	if !maps.Equal(actual, expected) {
		t.Fatalf("wrong friend metadata: got %v, want %v", actual, expected)
	}
}
