package backend

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

func TestPostgresOperatorStorageReadsAcrossHosts(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	suffix := strings.ToLower(rand.Text())
	private := StorageCollection{Key: "ops-private-" + suffix, ClientWritable: true}
	shared := StorageCollection{Key: "ops-shared-" + suffix, PublicRead: true}
	unlisted := StorageCollection{Key: "ops-hidden-" + suffix}
	collections := []StorageCollection{shared, private}
	start := func(store *Store) *httptest.Server {
		t.Helper()
		api, err := NewAPI(store, &Rooms{}, APIOptions{
			Templates:   []CharacterTemplate{{Key: "test", Name: "Test", Initial: []byte(`{}`)}},
			Collections: collections,
		})
		if err != nil {
			t.Fatal(err)
		}
		prepareTestPersistence(t, api)
		server := httptest.NewServer(api)
		t.Cleanup(server.Close)
		return server
	}
	primary, peer := start(first), start(second)
	owner := roomTestSession(t, ctx, first, Player, "game")
	another := roomTestSession(t, ctx, first, Player, "game")
	moderator := roomTestSession(t, ctx, first, Moderator, "operator")
	operator := roomTestSession(t, ctx, first, Operator, "operator")
	admin := roomTestSession(t, ctx, first, Admin, "operator")
	secret := &StoragePolicy{Read: StorageReadServer, ServerWriteOnly: true}
	const precise = "9007199254740993123456789"
	secrets, err := first.PutStorageObjects(ctx, []StorageWriteRequest{
		{Collection: private, Owner: owner.ID, Key: "alpha", Value: json.RawMessage(`{"stats":{"level":2,"score":` + precise + `},"tag":"red"}`), Policy: secret},
		{Collection: private, Owner: owner.ID, Key: "beta", Value: json.RawMessage(`{"stats":{"level":3},"tag":"red"}`)},
		{Collection: private, Owner: another.ID, Key: "alpha", Value: json.RawMessage(`{"stats":{"level":4},"tag":"blue"}`)},
		{Collection: shared, Owner: another.ID, Key: "alpha", Value: json.RawMessage(`{}`)},
		{Collection: unlisted, Owner: owner.ID, Key: "alpha", Value: json.RawMessage(`{}`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Only the other host installs definitions, after the objects exist.
	indexes := []StorageIndex{{Name: "level", Path: "stats.level", Kind: "number"}, {Name: "tag", Path: "tag", Kind: "string"}}
	registered := private
	registered.Indexes = indexes
	if err := second.RegisterIndexes(ctx, registered); err != nil {
		t.Fatal(err)
	}
	request := func(host *httptest.Server, session Session, method, path, body string, code int, output any) {
		t.Helper()
		roomTestRequest(t, ctx, host, method, path, session.AccessToken, body, code, output)
	}

	const root = "/v1/admin/storage"
	const objects = root + "/objects"
	detailURL := objects + "/" + private.Key + "/" + owner.ID + "/alpha"
	indexURL := root + "/" + private.Key + "/query"
	request(primary, Session{}, http.MethodGet, objects, "", http.StatusUnauthorized, nil)
	request(primary, owner, http.MethodGet, detailURL, "", http.StatusForbidden, nil)
	request(primary, owner, http.MethodGet, "/v1/storage/"+private.Key+"/alpha", "", http.StatusNotFound, nil)
	for _, path := range []string{objects, detailURL, root + "/collections"} {
		request(primary, moderator, http.MethodGet, path, "", http.StatusForbidden, nil)
	}
	request(primary, moderator, http.MethodPost, indexURL, `{"index":"tag"}`, http.StatusForbidden, nil)

	var catalog struct {
		Collections []operatorStorageCollection `json:"collections"`
	}
	request(primary, operator, http.MethodGet, root+"/collections", "", 200, &catalog)
	if len(catalog.Collections) != 2 || catalog.Collections[0].Key != private.Key ||
		!catalog.Collections[0].ClientWritable || catalog.Collections[0].PublicRead ||
		!reflect.DeepEqual(catalog.Collections[0].Indexes, indexes) ||
		catalog.Collections[1].Key != shared.Key || !catalog.Collections[1].PublicRead ||
		catalog.Collections[1].ClientWritable || catalog.Collections[1].Indexes == nil {
		t.Fatalf("wrong operator catalog: %+v", catalog)
	}
	var detail struct {
		operatorStorageRecord
		ValueJSON string `json:"value_json"`
	}
	request(peer, operator, http.MethodGet, detailURL, "", 200, &detail)
	if detail.Policy.Read != StorageReadServer || !detail.Policy.ServerWriteOnly ||
		detail.Revision != secrets[0].Revision || detail.FormatVersion != storageFormat ||
		!strings.Contains(detail.ValueJSON, precise) || !strings.Contains(string(detail.Value), precise) {
		t.Fatalf("operator did not receive complete lossless object detail: %+v", detail)
	}
	request(peer, operator, http.MethodGet, detailURL+"-missing", "", 404, nil)
	request(peer, operator, http.MethodGet, objects+"/"+unlisted.Key+"/"+owner.ID+"/alpha", "", 404, nil)

	pages := []StorageObjectRef{}
	query := objects + "?key=alpha&limit=1"
	after := ""
	for attempt := range 4 {
		var page operatorStoragePage
		host := primary
		if attempt%2 != 0 {
			host = peer
		}
		request(host, operator, http.MethodGet, query+after, "", 200, &page)
		if len(page.Objects) != 1 || page.Objects[0].Value != nil {
			t.Fatalf("page must have exactly one metadata entry: %+v", page)
		}
		pages = append(pages, page.Objects[0].StorageObjectRef)
		if page.Next == "" {
			break
		}
		if attempt == 0 {
			request(peer, operator, http.MethodGet, objects+"?key=beta&after="+page.Next, "", 400, nil)
			request(peer, operator, http.MethodGet, objects+"?key=alpha&owner_id="+owner.ID+"&after="+page.Next, "", 400, nil)
		}
		after = "&after=" + page.Next
	}
	want := []StorageObjectRef{{Collection: private.Key, Owner: owner.ID, Key: "alpha"},
		{Collection: private.Key, Owner: another.ID, Key: "alpha"},
		{Collection: shared.Key, Owner: another.ID, Key: "alpha"}}
	slices.SortFunc(want[:2], func(left, right StorageObjectRef) int { return strings.Compare(left.Owner, right.Owner) })
	if !slices.Equal(pages, want) {
		t.Fatalf("unstable filtered results: got %v, want %v", pages, want)
	}
	var byOwner operatorStoragePage
	request(primary, operator, http.MethodGet, objects+"?owner_id="+owner.ID, "", 200, &byOwner)
	if len(byOwner.Objects) != 2 || byOwner.Next != "" || byOwner.Objects[0].Key != "alpha" ||
		byOwner.Objects[0].Policy.Read != StorageReadServer || byOwner.Objects[1].Key != "beta" {
		t.Fatalf("owner lookup missed private data or ordering: %+v", byOwner)
	}
	for _, filters := range []string{"?after=%25", "?limit=65", "?key=x&key=y", "?owner_id=*", "?unexpected=x"} {
		request(peer, operator, http.MethodGet, objects+filters, "", 400, nil)
	}

	var result operatorStoragePage
	request(primary, operator, http.MethodPost, indexURL, `{"index":"tag","value":"red","limit":1}`, 200, &result)
	if len(result.Objects) != 1 || result.Objects[0].Key != "alpha" || result.Objects[0].Policy.Read != StorageReadServer ||
		result.Objects[0].Value != nil ||
		result.Next == "" {
		t.Fatalf("string query failed on private server-only data: %+v", result)
	}
	continued, err := json.Marshal(storageQuery{Index: "tag", Value: json.RawMessage(`"red"`), After: result.Next, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	request(peer, operator, http.MethodPost, indexURL+"?owner_id="+owner.ID, string(continued), 400, nil)
	result.Next = ""
	request(peer, operator, http.MethodPost, indexURL, string(continued), 200, &result)
	if len(result.Objects) != 1 || result.Objects[0].Key != "beta" || result.Next != "" {
		t.Fatalf("typed index continuation failed: %+v", result)
	}
	request(primary, operator, http.MethodPost, indexURL, `{"index":"level","min":2.5,"max":4}`, 200, &result)
	if len(result.Objects) != 2 ||
		!slices.ContainsFunc(result.Objects, func(object operatorStorageRecord) bool { return object.Key == "beta" && object.Owner == owner.ID }) ||
		!slices.ContainsFunc(result.Objects, func(object operatorStorageRecord) bool { return object.Key == "alpha" && object.Owner == another.ID }) {
		t.Fatalf("range query did not select the qualifying owners: %+v", result)
	}
	request(primary, operator, http.MethodPost, indexURL, `{"index":"level","min":4,"max":2}`, 400, nil)
	request(primary, operator, http.MethodPost, indexURL, `{"index":"missing"}`, 404, nil)
	request(primary, operator, http.MethodPost, indexURL+"?owner_id=*", `{"index":"tag"}`, 400, nil)

	const templates = "/v1/admin/acl/templates"
	template := staff.Template{Key: "ops-storage-" + suffix, Name: "Storage restriction", Permissions: []string{"rooms.read"}}
	body, err := json.Marshal(template)
	if err != nil {
		t.Fatal(err)
	}
	request(primary, admin, http.MethodPost, templates, string(body), 201, nil)
	request(peer, admin, http.MethodPatch, "/v1/admin/accounts/"+operator.ID+"/access",
		fmt.Sprintf(`{"previous":"","template":%q}`, template.Key), 204, nil)
	request(primary, operator, http.MethodGet, detailURL, "", 403, nil)
}
