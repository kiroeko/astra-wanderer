package backend

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestPostgresStorageCompoundQueryAcrossHosts(t *testing.T) {
	writer, peer := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	suffix := strings.ToLower(rand.Text())
	collection := StorageCollection{Key: "compound-" + suffix, PublicRead: true, ClientWritable: true,
		Indexes: []StorageIndex{
			{Name: "state", Path: "state", Kind: "string"},
			{Name: "score", Path: "score", Kind: "number"},
			{Name: "title", Path: "title", Kind: "string"},
			{Name: "feature", Path: "flag", Kind: "string",
				Filter: []StorageIndexFilter{{Path: "featured", Op: "eq", Value: json.RawMessage("true")}}},
		}}
	other := collection
	other.Key = "other-" + suffix
	host := func(store *Store, definition StorageCollection) *httptest.Server {
		t.Helper()
		api, err := NewAPI(store, &Rooms{}, APIOptions{Collections: []StorageCollection{definition, other},
			Templates: []CharacterTemplate{{Key: "test", Name: "Test", Initial: []byte("{}")}}})
		if err != nil {
			t.Fatal(err)
		}
		prepareTestPersistence(t, api)
		h := httptest.NewServer(api)
		t.Cleanup(h.Close)
		return h
	}
	first, second := host(writer, collection), host(peer, collection)
	partiallyConfigured := collection
	partiallyConfigured.Indexes = collection.Indexes[:2]
	subset := host(peer, partiallyConfigured)
	owner := roomTestSession(t, ctx, writer, Player, "game")
	viewer := roomTestSession(t, ctx, writer, Player, "game")
	another := roomTestSession(t, ctx, writer, Player, "game")
	moderator := roomTestSession(t, ctx, writer, Moderator, "operator")
	alternateModerator := roomTestSession(t, ctx, writer, Moderator, "operator")
	admin := roomTestSession(t, ctx, writer, Admin, "operator")
	ownerOnly := &StoragePolicy{Read: StorageReadOwner}
	serverOnly := &StoragePolicy{Read: StorageReadServer, ServerWriteOnly: true}
	const maxExact = "9007199254740993"
	const adjacent = "9007199254740992"
	rows := []StorageWriteRequest{
		{Owner: owner.ID, Key: "tie-a", Value: []byte("{\"state\":\"open\",\"score\":" + maxExact + ",\"title\":\"Z\",\"flag\":\"new\",\"featured\":true}")},
		{Owner: owner.ID, Key: "tie-b", Value: []byte("{\"state\":\"open\",\"score\":" + maxExact + ",\"title\":\"Z\"}")},
		{Owner: another.ID, Key: "last-title", Value: []byte("{\"state\":\"open\",\"score\":" + maxExact + ",\"title\":\"a\"}")},
		{Owner: another.ID, Key: "first-title", Value: []byte("{\"state\":\"open\",\"score\":" + maxExact + ",\"title\":\"A\"}")},
		{Owner: owner.ID, Key: "missing-title", Value: []byte("{\"state\":\"open\",\"score\":" + maxExact + ",\"title\":false}")},
		{Owner: owner.ID, Key: "smaller", Value: []byte("{\"state\":\"open\",\"score\":" + adjacent + ",\"title\":\"A\",\"flag\":\"new\",\"featured\":true}")},
		{Owner: owner.ID, Key: "closed", Value: []byte("{\"state\":\"closed\",\"score\":" + maxExact + ",\"title\":\"A\",\"flag\":\"new\",\"featured\":true}")},
		{Owner: owner.ID, Key: "missing-score", Value: []byte("{\"state\":\"open\",\"title\":\"B\",\"flag\":\"new\",\"featured\":true}")},
		{Owner: owner.ID, Key: "missing-both-a", Value: []byte("{\"state\":\"open\",\"title\":null,\"flag\":\"new\",\"featured\":true}")},
		{Owner: owner.ID, Key: "missing-both-b", Value: []byte("{\"state\":\"open\",\"score\":1e1024,\"flag\":\"new\",\"featured\":true}")},
		{Owner: owner.ID, Key: "filtered-out", Value: []byte("{\"state\":\"open\",\"score\":" + adjacent + ",\"flag\":\"new\",\"featured\":false}")},
		{Owner: owner.ID, Key: "owner-only", Value: []byte("{\"state\":\"open\",\"score\":" + maxExact + ",\"title\":\"0\"}"), Policy: ownerOnly},
		{Owner: owner.ID, Key: "server-only", Value: []byte("{\"state\":\"open\",\"score\":" + maxExact + ",\"title\":\"A\"}"), Policy: serverOnly},
		{Owner: SystemStorageOwner, Key: "system", Value: []byte("{\"state\":\"open\",\"score\":" + maxExact + ",\"title\":\"A\"}"), Policy: serverOnly},
	}
	for i := range rows {
		rows[i].Collection = collection
	}
	if _, err := writer.PutStorageObjects(ctx, rows); err != nil {
		t.Fatal(err)
	}
	request := func(h *httptest.Server, session Session, method, path, payload string, code int, out any) {
		t.Helper()
		roomTestRequest(t, ctx, h, method, path, session.AccessToken, payload, code, out)
	}
	gamePath := "/v1/storage/" + collection.Key + "/query?owner_id=*"
	operatorPath := "/v1/admin/storage/" + collection.Key + "/query"
	compose := storageQuery{
		All:   []storageCondition{{Index: "state", Value: []byte("\"open\"")}},
		Any:   []storageCondition{{Index: "score", Min: []byte(maxExact)}, {Index: "feature", Value: []byte("\"new\"")}},
		Order: []storageSort{{Index: "score", Descending: true}, {Index: "title"}},
		Limit: 1,
	}
	encoded := func(query storageQuery) string {
		t.Helper()
		raw, err := json.Marshal(query)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	want := []string{"first-title", "tie-a", "tie-b", "last-title", "missing-title", "smaller", "missing-score", "missing-both-a", "missing-both-b"}
	cycle := compose
	for i, key := range want {
		h := []*httptest.Server{first, second}[i%2]
		var page storageResults
		request(h, viewer, http.MethodPost, gamePath, encoded(cycle), 200, &page)
		if len(page.Objects) != 1 || page.Objects[0].Key != key || (page.Next == "") != (i == len(want)-1) {
			t.Fatalf("page %d: got %+v, want %s", i, page, key)
		}
		cycle.After = page.Next
		if i == 0 {
			for _, changed := range []storageQuery{
				{All: compose.All, Any: compose.Any, Order: compose.Order, Limit: 2, After: page.Next},
				{All: compose.All, Order: compose.Order, Limit: 1, After: page.Next},
				{All: compose.All, Any: compose.Any, Order: []storageSort{{Index: "score"}}, Limit: 1, After: page.Next},
				{All: compose.All, Any: compose.Any, Order: compose.Order, Limit: 1, After: page.Next + "+"},
			} {
				request(second, viewer, http.MethodPost, gamePath, encoded(changed), 400, nil)
			}
			request(second, owner, http.MethodPost, gamePath, encoded(cycle), 400, nil)
			request(second, viewer, http.MethodPost, "/v1/storage/"+other.Key+"/query?owner_id=*", encoded(cycle), 400, nil)
			request(second, viewer, http.MethodPost, strings.Replace(gamePath, "=*", "="+owner.ID, 1), encoded(cycle), 400, nil)
			request(second, admin, http.MethodPost, operatorPath, encoded(cycle), 400, nil)
		}
	}
	check := func(h *httptest.Server, session Session, path, body string, expected ...string) {
		t.Helper()
		var page storageResults
		request(h, session, http.MethodPost, path, body, 200, &page)
		keys := make([]string, 0, len(page.Objects))
		for _, object := range page.Objects {
			keys = append(keys, object.Key)
		}
		if !slices.Equal(keys, expected) {
			t.Fatalf("got %v, want %v for %s", keys, expected, body)
		}
	}
	check(second, owner, gamePath, "{\"index\":\"score\",\"value\":"+maxExact+",\"all\":[{\"index\":\"state\",\"value\":\"open\"}],"+
		"\"order\":[{\"index\":\"title\",\"descending\":true}]}", "last-title", "tie-a", "tie-b", "first-title", "owner-only", "missing-title")
	check(second, viewer, gamePath, "{\"any\":[{\"index\":\"score\",\"value\":"+adjacent+"},{\"index\":\"feature\",\"value\":\"new\"}],"+
		"\"order\":[{\"index\":\"title\"}]}", "closed", "smaller", "missing-score", "tie-a", "filtered-out", "missing-both-a", "missing-both-b")
	check(second, viewer, strings.Replace(gamePath, "=*", "="+another.ID, 1), "{\"order\":[{\"index\":\"score\"},{\"index\":\"title\"}]}", "first-title", "last-title")
	for _, body := range []string{
		"{}", "{\"value\":1}", "{\"all\":[{\"index\":\"unknown\"}]}", "{\"order\":[{\"index\":\"unknown\"}]}",
		"{\"order\":[{\"index\":\"score\"},{\"index\":\"score\"}]}", "{\"order\":[{},{},{}]}",
		"{\"all\":[{\"index\":\"score\",\"value\":\"9007199254740993\"}]}",
		"{\"all\":[{\"index\":\"score\",\"value\":1,\"min\":1}]}",
		"{\"any\":[{\"index\":\"title\",\"min\":1}]}",
		"{\"index\":\"score\",\"min\":" + maxExact + ",\"max\":" + adjacent + "}",
		"{\"index\":\"score\",\"value\":1e1024}", "{\"index\":\"score\",\"value\":1e-1024}",
		"{\"all\":[" + strings.Repeat("{\"index\":\"score\"},", 8) + "{\"index\":\"score\"}]}",
	} {
		request(first, viewer, http.MethodPost, gamePath, body, 400, nil)
	}
	request(subset, viewer, http.MethodPost, gamePath, encoded(compose), 400, nil)
	request(subset, moderator, http.MethodPost, operatorPath, encoded(compose), 403, nil)
	grant := func(session Session, verb, id string) {
		t.Helper()
		path := "/v1/admin/storage/grants/" + session.ID + "/" + collection.Key
		body := strings.NewReader(`{"reason":"query fixture"}`)
		req, err := http.NewRequestWithContext(ctx, verb, first.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+admin.AccessToken)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", id)
		resp, err := first.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("storage grant %s returned %d", verb, resp.StatusCode)
		}
	}
	grant(moderator, http.MethodPut, "grant-index")
	grant(alternateModerator, http.MethodPut, "grant-index-alt")
	operatorResults := func(h *httptest.Server, who Session, path string, query storageQuery) operatorStoragePage {
		var page operatorStoragePage
		request(h, who, http.MethodPost, path, encoded(query), 200, &page)
		for _, object := range page.Objects {
			if object.Value != nil {
				t.Fatal("operator listing returned document body")
			}
		}
		return page
	}
	adminPage := operatorResults(subset, admin, operatorPath+"?owner_id=@system", compose)
	if len(adminPage.Objects) != 1 || adminPage.Objects[0].Key != "system" || adminPage.Next != "" {
		t.Fatalf("global admin missed system object: %+v", adminPage)
	}
	request(second, moderator, http.MethodPost, operatorPath+"?owner_id=@system", encoded(compose), 403, nil)
	request(second, moderator, http.MethodPost, strings.Replace(operatorPath, collection.Key, other.Key, 1), encoded(compose), 403, nil)

	opFirst := operatorResults(subset, moderator, operatorPath, compose)
	if len(opFirst.Objects) != 1 || opFirst.Next == "" {
		t.Fatalf("scoped operator failed to search committed indexes on another host: %+v", opFirst)
	}
	cycle = compose
	cycle.After = opFirst.Next
	request(second, alternateModerator, http.MethodPost, operatorPath, encoded(cycle), 400, nil)
	request(second, admin, http.MethodPost, operatorPath, encoded(cycle), 400, nil)
	opSecond := operatorResults(first, moderator, operatorPath, cycle)
	if len(opSecond.Objects) != 1 || opSecond.Objects[0].Key == opFirst.Objects[0].Key {
		t.Fatalf("operator continuation repeated: %+v %+v", opFirst, opSecond)
	}
	wide := compose
	wide.Limit = 64
	scoped := operatorResults(subset, moderator, operatorPath, wide)
	scopedKeys := make([]string, 0, len(scoped.Objects))
	for _, object := range scoped.Objects {
		scopedKeys = append(scopedKeys, object.Key)
	}
	if len(scopedKeys) != len(want)+2 || !slices.Contains(scopedKeys, "server-only") ||
		!slices.Contains(scopedKeys, "owner-only") || slices.Contains(scopedKeys, "system") {
		t.Fatalf("wrong scoped operator visibility: %v", scopedKeys)
	}
	grant(moderator, http.MethodDelete, "revoke-index")
	request(second, moderator, http.MethodPost, operatorPath, encoded(cycle), 403, nil)

	// Deleting the object at a continuation boundary does not invalidate its position.
	cycle = compose
	firstPage := storageResults{}
	request(first, viewer, http.MethodPost, gamePath, encoded(cycle), 200, &firstPage)
	deleted := firstPage.Objects[0]
	path := fmt.Sprintf("/v1/storage/%s/%s?revision=%s", collection.Key, deleted.Key, deleted.Revision)
	request(first, another, http.MethodDelete, path, "", 204, nil)
	cycle.After = firstPage.Next
	check(second, viewer, gamePath, encoded(cycle), "tie-a")
}
