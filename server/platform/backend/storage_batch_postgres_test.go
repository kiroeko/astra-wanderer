package backend

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresStorageBatchAuthorizationAndRollback(t *testing.T) {
	store := testPostgresStore(t)
	ctx := t.Context()
	newSession := func() Session {
		t.Helper()
		username, password := rand.Text(), rand.Text()
		if _, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: username, DisplayName: "Batch test", Password: password}, Player); err != nil {
			t.Fatal(err)
		}
		session, err := store.Login(ctx, username, password)
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	owner, visitor := newSession(), newSession()
	index := StorageIndex{Name: "marker", Path: "marker", Kind: "string"}
	private := StorageCollection{Key: "batch-private", ClientWritable: true, Indexes: []StorageIndex{index}}
	public := StorageCollection{Key: "batch-public", PublicRead: true, ClientWritable: true}
	readOnly := StorageCollection{Key: "batch-read-only"}
	netConfig := netcode.DefaultServerConfig(nil)
	netConfig.RequireReservations = true
	server, err := netcode.NewServer(idleTransport{}, netConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	rooms, err := NewRooms(server, roomdirectory.Node{ID: "batch-server", API: "http://127.0.0.1:7080", UDP: "127.0.0.1:7000"},
		[]Mode{{Key: "idle", Options: netcode.RoomOptions{Config: netcode.DefaultRoomConfig(),
			NewWorld: func([]byte) (netcode.World, error) { return idleWorld{}, nil }}}})
	if err != nil {
		t.Fatal(err)
	}
	api, err := NewAPI(store, rooms, APIOptions{
		Templates:   []CharacterTemplate{{Key: "idle", Name: "Idle", Initial: json.RawMessage(`{}`)}},
		Collections: []StorageCollection{private, public, readOnly},
	})
	if err != nil {
		t.Fatal(err)
	}
	prepareTestPersistence(t, api)

	batch := func(token, operation, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/storage/batch/"+operation,
			strings.NewReader(`{"objects":[`+body+`]}`))
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		api.ServeHTTP(response, request)
		return response
	}
	check := func(response *httptest.ResponseRecorder, want int) {
		t.Helper()
		if response.Code != want {
			t.Fatalf("HTTP %d, want %d: %s", response.Code, want, response.Body)
		}
	}
	objects := func(response *httptest.ResponseRecorder) []StorageObject {
		t.Helper()
		check(response, http.StatusOK)
		var body StorageBatch[StorageObject]
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body.Objects
	}
	mutation := func(collection, key, revision, marker string) string {
		return fmt.Sprintf(`{"collection":%q,"key":%q,"revision":%q,"value":{"marker":%q}}`,
			collection, key, revision, marker)
	}
	deletion := func(collection, key, revision string) string {
		return fmt.Sprintf(`{"collection":%q,"key":%q,"revision":%q}`, collection, key, revision)
	}
	const readOriginals = `{"collection":"batch-private","key":"a"},{"collection":"batch-private","key":"b"}`
	check(batch("", "read", readOriginals), http.StatusUnauthorized)

	created := objects(batch(owner.AccessToken, "write", strings.Join([]string{
		mutation(private.Key, "b", "", "original"), mutation(public.Key, "profile", "", "public"),
		mutation(private.Key, "a", "", "original"),
	}, ",")))
	if len(created) != 3 || created[0].Key != "b" || created[1].Key != "profile" || created[2].Key != "a" {
		t.Fatalf("batch write did not preserve request order: %+v", created)
	}
	originalA, originalB := created[2].Revision, created[0].Revision
	publicRef := fmt.Sprintf(`{"collection":"batch-public","owner_id":%q,"key":"profile"}`, owner.ID)
	privateRef := fmt.Sprintf(`{"collection":"batch-private","owner_id":%q,"key":"a"}`, owner.ID)
	got := objects(batch(visitor.AccessToken, "read", publicRef+`,{"collection":"batch-private","key":"missing"},`+publicRef))
	if len(got) != 1 || got[0].Owner != owner.ID || got[0].Key != "profile" {
		t.Fatalf("public read, missing row, or duplicate read: %+v", got)
	}
	check(batch(visitor.AccessToken, "read", publicRef+","+privateRef), http.StatusForbidden)
	check(batch(visitor.AccessToken, "write", strings.TrimSuffix(publicRef, "}")+`,"value":{}}`), http.StatusForbidden)
	check(batch(owner.AccessToken, "write", mutation(private.Key, "forbidden-batch", "", "new")+","+
		mutation(readOnly.Key, "readonly", "", "new")), http.StatusForbidden)
	if left := objects(batch(owner.AccessToken, "read", `{"collection":"batch-private","key":"forbidden-batch"}`)); len(left) != 0 {
		t.Fatalf("unauthorized batch partly applied: %+v", left)
	}
	check(batch(owner.AccessToken, "write", mutation(private.Key, "a", originalA, "new")+","+
		mutation(private.Key, "a", originalA, "duplicate")), http.StatusBadRequest)

	check(batch(owner.AccessToken, "write", mutation(private.Key, "a", originalA, "new")+","+
		mutation(private.Key, "b", rand.Text(), "new")), http.StatusConflict)
	check(batch(owner.AccessToken, "delete", deletion(private.Key, "a", originalA)+","+
		deletion(private.Key, "b", rand.Text())), http.StatusConflict)
	got = objects(batch(owner.AccessToken, "read", readOriginals))
	if len(got) != 2 || got[0].Revision != originalA || got[1].Revision != originalB {
		t.Fatalf("failed batch changed original rows: %+v", got)
	}
	search := func(marker string) []StorageObject {
		t.Helper()
		input, _ := json.Marshal(marker)
		result, err := store.searchStorage(ctx, private.Key, owner.ID, "", index, storageQuery{Value: input})
		if err != nil {
			t.Fatal(err)
		}
		return result.Objects
	}
	if len(search("new")) != 0 || len(search("original")) != 2 {
		t.Fatal("failed write or delete left the search index out of sync")
	}

	changes := []string{mutation(private.Key, "a", originalA, "first") + "," + mutation(private.Key, "b", originalB, "first"),
		mutation(private.Key, "b", originalB, "second") + "," + mutation(private.Key, "a", originalA, "second")}
	outcomes := make(chan *httptest.ResponseRecorder, len(changes))
	start := make(chan struct{})
	for _, body := range changes {
		go func() {
			<-start
			outcomes <- batch(owner.AccessToken, "write", body)
		}()
	}
	close(start)
	first, second := <-outcomes, <-outcomes
	if first.Code != http.StatusOK {
		first, second = second, first
	}
	updated := objects(first)
	check(second, http.StatusConflict)
	if len(updated) != 2 || len(search("original")) != 0 || len(search("first"))+len(search("second")) != 2 {
		t.Fatalf("concurrent batches partially wrote or left stale indexes: %+v", updated)
	}
	check(batch(owner.AccessToken, "delete", deletion(private.Key, updated[0].Key, updated[0].Revision)+","+
		deletion(private.Key, updated[1].Key, updated[1].Revision)), http.StatusNoContent)
	if len(objects(batch(owner.AccessToken, "read", readOriginals))) != 0 || len(search("first"))+len(search("second")) != 0 {
		t.Fatal("successful delete left objects or index values behind")
	}
}
