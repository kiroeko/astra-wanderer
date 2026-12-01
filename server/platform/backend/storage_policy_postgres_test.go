package backend

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresStorageObjectPolicy(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	login := func() Session {
		t.Helper()
		username, password := rand.Text(), rand.Text()
		if _, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: username, DisplayName: "Storage policy", Password: password}, Player); err != nil {
			t.Fatal(err)
		}
		session, err := store.Login(ctx, username, password)
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	owner, visitor := login(), login()
	suffix := rand.Text()
	shared := StorageCollection{Key: "acl-shared-" + suffix, PublicRead: true, ClientWritable: true,
		Indexes: []StorageIndex{{Name: "tag", Path: "tag", Kind: "string"}}}
	private := StorageCollection{Key: "acl-private-" + suffix, ClientWritable: true}
	readOnly := StorageCollection{Key: "acl-readonly-" + suffix, PublicRead: true}

	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true
	server, err := netcode.NewServer(idleTransport{}, config)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	rooms, err := NewRooms(server, roomdirectory.Node{ID: "acl-test", API: "http://127.0.0.1:7080", UDP: "127.0.0.1:7000"},
		[]Mode{{Key: "idle", Options: netcode.RoomOptions{Config: netcode.DefaultRoomConfig(),
			NewWorld: func([]byte) (netcode.World, error) { return idleWorld{}, nil }}}})
	if err != nil {
		t.Fatal(err)
	}
	api, err := NewAPI(store, rooms, APIOptions{
		Templates:   []CharacterTemplate{{Key: "idle", Name: "Idle", Initial: json.RawMessage(`{}`)}},
		Collections: []StorageCollection{shared, private, readOnly},
	})
	if err != nil {
		t.Fatal(err)
	}
	prepareTestPersistence(t, api)
	const marker = `{"tag":"one"}`
	created, err := store.PutStorageObjects(ctx, []StorageWriteRequest{
		{Collection: shared, Owner: owner.ID, Key: "a", Value: json.RawMessage(marker)},
		{Collection: shared, Owner: owner.ID, Key: "b", Value: json.RawMessage(marker), Policy: &StoragePolicy{ServerWriteOnly: true}},
		{Collection: shared, Owner: owner.ID, Key: "c", Value: json.RawMessage(marker), Policy: &StoragePolicy{Read: StorageReadOwner}},
		{Collection: shared, Owner: owner.ID, Key: "d", Value: json.RawMessage(marker), Policy: &StoragePolicy{Read: StorageReadServer}},
		{Collection: private, Owner: owner.ID, Key: "own", Value: json.RawMessage(marker), Policy: &StoragePolicy{}},
		{Collection: readOnly, Owner: owner.ID, Key: "own", Value: json.RawMessage(marker), Policy: &StoragePolicy{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	request := func(player Session, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+player.AccessToken)
		resp := httptest.NewRecorder()
		api.ServeHTTP(resp, req)
		return resp
	}
	status := func(resp *httptest.ResponseRecorder, want int) {
		t.Helper()
		if resp.Code != want {
			t.Fatalf("HTTP %d, want %d: %s", resp.Code, want, resp.Body)
		}
	}
	page := func(resp *httptest.ResponseRecorder, expected ...string) storageResults {
		t.Helper()
		status(resp, http.StatusOK)
		var result storageResults
		if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		keys := make([]string, 0, len(result.Objects))
		for _, object := range result.Objects {
			keys = append(keys, object.Key)
		}
		if !slices.Equal(keys, expected) {
			t.Fatalf("read returned %v, expected %v", keys, expected)
		}
		return result
	}
	path := "/v1/storage/" + shared.Key
	byOwner := "?owner_id=" + owner.ID
	status(request(visitor, http.MethodGet, path+"/a"+byOwner, ""), http.StatusOK)
	status(request(visitor, http.MethodGet, path+"/c"+byOwner, ""), http.StatusNotFound)
	status(request(owner, http.MethodGet, path+"/c", ""), http.StatusOK)
	status(request(owner, http.MethodGet, path+"/d", ""), http.StatusNotFound)
	status(request(visitor, http.MethodGet, "/v1/storage/"+private.Key+"/own"+byOwner, ""), http.StatusForbidden)
	status(request(owner, http.MethodPut, "/v1/storage/"+readOnly.Key+"/own", fmt.Sprintf(`{"revision":%q,"value":{}}`, created[5].Revision)), http.StatusForbidden)
	page(request(visitor, http.MethodGet, path+byOwner, ""), "a", "b")
	page(request(owner, http.MethodGet, path, ""), "a", "b", "c")

	refs := make([]StorageObjectRef, 0, 4)
	for _, object := range created[:4] {
		refs = append(refs, StorageObjectRef{Collection: object.Collection, Owner: object.Owner, Key: object.Key})
	}
	payload, _ := json.Marshal(StorageBatch[StorageObjectRef]{Objects: refs})
	page(request(visitor, http.MethodPost, "/v1/storage/batch/read", string(payload)), "a", "b")
	page(request(owner, http.MethodPost, "/v1/storage/batch/read", string(payload)), "a", "b", "c")
	page(request(visitor, http.MethodPost, path+"/query"+byOwner, `{"index":"tag","value":"one"}`), "a", "b")
	page(request(owner, http.MethodPost, path+"/query?owner_id=*", `{"index":"tag"}`), "a", "b", "c")
	first := page(request(visitor, http.MethodPost, path+"/query?owner_id=*", `{"index":"tag","limit":1}`), "a")
	if first.Next == "" {
		t.Fatal("query omitted the next result")
	}
	query, _ := json.Marshal(storageQuery{Index: "tag", Limit: 1, After: first.Next})
	last := page(request(visitor, http.MethodPost, path+"/query?owner_id=*", string(query)), "b")
	if last.Next != "" {
		t.Fatal("hidden index rows made the query advertise another page")
	}

	mutate := func(key, revision, value string) string {
		return fmt.Sprintf(`{"collection":%q,"key":%q,"revision":%q,"value":%s}`, shared.Key, key, revision, value)
	}
	remove := func(key, revision string) string {
		return fmt.Sprintf(`{"collection":%q,"key":%q,"revision":%q}`, shared.Key, key, revision)
	}
	writes := `{"objects":[` + mutate("a", created[0].Revision, `{"tag":"new"}`) + "," + mutate("b", created[1].Revision, marker) + "]}"
	status(request(owner, http.MethodPost, "/v1/storage/batch/write", writes), http.StatusForbidden)
	deletes := `{"objects":[` + remove("a", created[0].Revision) + "," + remove("b", created[1].Revision) + "]}"
	status(request(owner, http.MethodPost, "/v1/storage/batch/delete", deletes), http.StatusForbidden)
	storeRows, err := store.ReadStorageObjects(ctx, refs)
	if err != nil || len(storeRows) != 4 || storeRows[0].Revision != created[0].Revision || storeRows[3].Policy.Read != StorageReadServer {
		t.Fatalf("trusted store lost protected data or allowed a partial mutation: %+v, %v", storeRows, err)
	}
	page(request(visitor, http.MethodPost, path+"/query?owner_id=*", `{"index":"tag","value":"new"}`))
	status(request(owner, http.MethodDelete, path+"/b?revision="+created[1].Revision, ""), http.StatusForbidden)
	status(request(owner, http.MethodPut, path+"/d", fmt.Sprintf(`{"revision":%q,"value":{}}`, created[3].Revision)), http.StatusForbidden)
	status(request(owner, http.MethodPut, path+"/a", fmt.Sprintf(`{"revision":%q,"value":{},"policy":{"read":2}}`, created[0].Revision)), http.StatusBadRequest)

	kept, err := store.PutStorageObject(ctx, shared, owner.ID, "b", created[1].Revision, json.RawMessage(marker))
	if err != nil || !kept.Policy.ServerWriteOnly {
		t.Fatalf("value update did not preserve existing policy: %+v, %v", kept, err)
	}
	reset, err := peer.SetStorageObjectPolicy(ctx, refs[1], kept.Revision, StoragePolicy{})
	if err != nil {
		t.Fatal(err)
	}
	status(request(owner, http.MethodPut, path+"/b", fmt.Sprintf(`{"revision":%q,"value":%s}`, reset.Revision, marker)), http.StatusOK)

	// The old revision can be consumed by the player's write or by changing
	// the policy on another host, but never by both.
	start, changed, mutated := make(chan struct{}), make(chan error, 1), make(chan *httptest.ResponseRecorder, 1)
	go func() {
		<-start
		_, err := peer.SetStorageObjectPolicy(ctx, refs[0], created[0].Revision, StoragePolicy{Read: StorageReadServer})
		changed <- err
	}()
	go func() {
		<-start
		mutated <- request(owner, http.MethodPut, path+"/a", fmt.Sprintf(`{"revision":%q,"value":{"tag":"raced"}}`, created[0].Revision))
	}()
	close(start)
	policyErr, response := <-changed, <-mutated
	if policyErr == nil {
		status(response, http.StatusForbidden)
		status(request(owner, http.MethodGet, path+"/a", ""), http.StatusNotFound)
	} else {
		if !errors.Is(policyErr, ErrConflict) {
			t.Fatalf("policy CAS error: %v", policyErr)
		}
		status(response, http.StatusOK)
	}
}
