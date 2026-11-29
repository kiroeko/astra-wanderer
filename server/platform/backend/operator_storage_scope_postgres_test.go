package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

func TestPostgresOperatorStorageScopedAccessAcrossHosts(t *testing.T) {
	entryStore, workerStore := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	allowed, other := operatorStorageFixtureCollection(), operatorStorageFixtureCollection()
	allowed.ClientWritable = true
	allowed.PublicRead = true
	start := func(store *Store) *httptest.Server {
		t.Helper()
		api, err := NewAPI(store, &Rooms{}, APIOptions{
			Templates: []CharacterTemplate{{Key: "fixture", Name: "Fixture", Initial: []byte(`{}`)}}, Collections: []StorageCollection{allowed, other},
		})
		if err != nil {
			t.Fatal(err)
		}
		prepareTestPersistence(t, api)
		host := httptest.NewServer(api)
		t.Cleanup(host.Close)
		return host
	}
	entry, worker := start(entryStore), start(workerStore)
	admin := roomTestSession(t, ctx, entryStore, Admin, "operator")
	moderator := roomTestSession(t, ctx, workerStore, Moderator, "operator")
	operator := roomTestSession(t, ctx, entryStore, Operator, "operator")
	owner := roomTestSession(t, ctx, entryStore, Player, "game")
	second := roomTestSession(t, ctx, workerStore, Player, "game")
	const base = "/v1/admin/storage"
	objects := base + "/objects"
	object := func(collection, owner, key string) string {
		return objects + "/" + collection + "/" + owner + "/" + key
	}
	index := func(key string) string { return base + "/" + key + "/query" }
	grants := base + "/grants/" + moderator.ID
	grant := grants + "/" + allowed.Key
	call := func(host *httptest.Server, session Session, method, path, key, body string, status int, response any) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, host.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+session.AccessToken)
		req.Header.Set("Idempotency-Key", key)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := host.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != status {
			data, _ := io.ReadAll(res.Body)
			t.Fatalf("%s %s HTTP %d want %d: %s", method, path, res.StatusCode, status, data)
		}
		if response != nil {
			if err := json.NewDecoder(res.Body).Decode(response); err != nil {
				t.Fatal(err)
			}
		}
	}
	created, err := entryStore.PutStorageObjects(ctx, []StorageWriteRequest{
		{Collection: allowed, Owner: owner.ID, Key: "alpha", Value: []byte(`{"tag":"old"}`)},
		{Collection: allowed, Owner: second.ID, Key: "beta", Value: []byte(`{"tag":"old"}`)},
		{Collection: other, Owner: owner.ID, Key: "private", Value: []byte(`{"tag":"old"}`)},
		{Collection: allowed, Owner: SystemStorageOwner, Key: "gamma", Value: []byte(`{"tag":"old"}`),
			Policy: &StoragePolicy{Read: StorageReadServer, ServerWriteOnly: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := object(allowed.Key, owner.ID, "alpha")
	var permissions staff.Access
	call(worker, moderator, "GET", "/v1/admin/access", "", "", 200, &permissions)
	if slices.Contains(permissions.Permissions, scopedStoragePermission) {
		t.Fatal("unassigned storage page was advertised")
	}
	call(worker, moderator, "GET", base+"/collections", "", "", 403, nil)
	call(worker, moderator, "GET", grants, "", "", 403, nil)
	var current struct{ Collections []string }
	call(worker, admin, "GET", grants, "", "", 200, &current)
	if current.Collections == nil || len(current.Collections) != 0 {
		t.Fatalf("an unassigned operator needs an empty collection array: %+v", current)
	}
	const reason = `{"reason":"授权测试集合"}`
	call(worker, moderator, "PUT", grant, "illegal", reason, 403, nil)
	call(entry, admin, "PUT", base+"/grants/"+owner.ID+"/"+allowed.Key, "player-grant", reason, 403, nil)
	var result, repeated storageGrantReceipt
	call(entry, admin, "PUT", grant, "scope-one", reason, 200, &result)
	call(worker, admin, "PUT", grant, "scope-one", reason, 200, &repeated)
	if result != repeated || !result.Changed || !result.Granted || result.Collection != allowed.Key {
		t.Fatalf("grant replay differed: %+v %+v", result, repeated)
	}
	call(worker, admin, "GET", grants, "", "", 200, &current)
	if !slices.Equal(current.Collections, []string{allowed.Key}) {
		t.Fatalf("wrong assigned scope: %+v", current)
	}
	scopedTemplate := "scope-" + moderator.ID
	call(entry, admin, "POST", "/v1/admin/acl/templates", "", fmt.Sprintf(`{"key":%q,"name":"Collection moderator",
		"permissions":["storage.moderate"]}`, scopedTemplate), 201, nil)
	call(worker, admin, "PATCH", "/v1/admin/accounts/"+operator.ID+"/access", "",
		fmt.Sprintf(`{"previous":"","template":%q}`, scopedTemplate), 204, nil)
	call(worker, operator, "GET", base+"/collections", "", "", 403, nil)
	call(entry, admin, "PUT", base+"/grants/"+operator.ID+"/"+allowed.Key, "operator-scope", reason, 200, nil)
	call(worker, operator, "GET", path, "", "", 200, nil)
	call(worker, operator, "GET", object(other.Key, owner.ID, "private"), "", "", 403, nil)
	call(worker, moderator, "GET", "/v1/admin/access", "", "", 200, &permissions)
	if !slices.Contains(permissions.Permissions, scopedStoragePermission) || slices.Contains(permissions.Permissions, "storage.read") {
		t.Fatalf("moderation promoted to global storage access: %+v", permissions)
	}
	var catalog struct{ Collections []operatorStorageCollection }
	call(worker, moderator, "GET", base+"/collections", "", "", 200, &catalog)
	if len(catalog.Collections) != 1 || catalog.Collections[0].Key != allowed.Key || !catalog.Collections[0].CanUpdate ||
		catalog.Collections[0].CanCreate || catalog.Collections[0].CanDelete || len(catalog.Collections[0].Indexes) != 1 {
		t.Fatalf("wrong moderator scope or actions: %+v", catalog)
	}
	var page operatorStoragePage
	call(worker, moderator, "GET", objects+"?limit=1", "", "", 200, &page)
	if len(page.Objects) != 1 || page.Next == "" || page.Objects[0].Collection != allowed.Key || page.Objects[0].Owner == SystemStorageOwner {
		t.Fatalf("unfiltered list leaked a collection or owner: %+v", page)
	}
	firstPage := page.Next
	page = operatorStoragePage{}
	call(entry, moderator, "GET", objects+"?limit=1&after="+firstPage, "", "", 200, &page)
	if len(page.Objects) != 1 || page.Next != "" || page.Objects[0].Collection != allowed.Key || page.Objects[0].Owner == SystemStorageOwner {
		t.Fatalf("second page escaped scope: %+v", page)
	}
	badAnchor := operatorStorageCursor(StorageObjectRef{}, StorageObjectRef{Collection: other.Key, Owner: owner.ID, Key: "private"})
	call(worker, moderator, "GET", objects+"?after="+badAnchor, "", "", 403, nil)
	call(worker, moderator, "GET", objects+"?collection="+other.Key, "", "", 403, nil)
	call(worker, moderator, "GET", object(other.Key, owner.ID, "private"), "", "", 403, nil)
	call(worker, moderator, "GET", object(allowed.Key, SystemStorageOwner, "gamma"), "", "", 403, nil)
	call(worker, operator, "GET", object(allowed.Key, SystemStorageOwner, "gamma"), "", "", 403, nil)
	call(worker, admin, "GET", object(allowed.Key, SystemStorageOwner, "gamma"), "", "", 200, nil)
	call(worker, moderator, "POST", index(other.Key), "", `{"index":"tag"}`, 403, nil)
	call(worker, moderator, "POST", index(allowed.Key)+"?owner_id=%40system", "", `{"index":"tag"}`, 403, nil)
	var indexed struct{ Objects []operatorStorageRecord }
	call(worker, moderator, "POST", index(allowed.Key), "", `{"index":"tag","value":"old"}`, 200, &indexed)
	if len(indexed.Objects) != 2 || slices.ContainsFunc(indexed.Objects, func(row operatorStorageRecord) bool { return row.Owner == SystemStorageOwner }) {
		t.Fatalf("indexed search leaked system data: %+v", indexed)
	}
	call(worker, admin, "POST", index(allowed.Key), "", `{"index":"tag","value":"old"}`, 200, &indexed)
	if len(indexed.Objects) != 3 {
		t.Fatalf("administrator could not see all indexed rows: %+v", indexed)
	}
	call(worker, owner, "GET", "/v1/storage/"+allowed.Key+"/gamma?owner_id=%40system", "", "", 400, nil)
	call(worker, moderator, "PUT", object(allowed.Key, owner.ID, "new"), "no-create", operatorStorageTestUpdate("", "new"), 403, nil)
	call(worker, moderator, "DELETE", path, "no-delete", fmt.Sprintf(`{"revision":%q,"reason":"test"}`, created[0].Revision), 403, nil)
	policyOverride := fmt.Sprintf(`{"revision":%q,"value":{},"reason":"test","policy":{"read_access":2,"server_write_only":true}}`, created[0].Revision)
	call(worker, moderator, "PUT", path, "no-policy", policyOverride, 403, nil)
	call(worker, moderator, "PUT", object(other.Key, owner.ID, "private"), "no-scope", operatorStorageTestUpdate(created[2].Revision, "unscoped"), 403, nil)
	call(worker, moderator, "PUT", object(allowed.Key, SystemStorageOwner, "gamma"), "no-system", operatorStorageTestUpdate(created[3].Revision, "system"), 403, nil)
	writeBody := operatorStorageTestUpdate(created[0].Revision, "not-for-audit")
	var write, replay operatorStorageReceipt
	call(worker, moderator, "PUT", path, "same-write", writeBody, 200, &write)
	call(entry, moderator, "PUT", path, "same-write", writeBody, 200, &replay)
	if write != replay || write.Revision == created[0].Revision || write.Revision == "" {
		t.Fatalf("scoped write receipt failed: %+v %+v", write, replay)
	}
	call(entry, owner, "GET", "/v1/storage/"+allowed.Key+"/alpha", "", "", 200, nil)
	operatorStorageTestIndex(t, entryStore, allowed, owner.ID, "not-for-audit", 1)
	call(entry, admin, "DELETE", grant, "revoke-one", reason, 200, &result)
	if result.Granted || !result.Changed {
		t.Fatalf("revoke receipt did not report removal: %+v", result)
	}
	call(worker, moderator, "GET", base+"/collections", "", "", 403, nil)
	call(worker, moderator, "GET", objects+"?limit=1&after="+firstPage, "", "", 403, nil)
	call(worker, moderator, "GET", path, "", "", 403, nil)
	call(worker, moderator, "POST", index(allowed.Key), "", `{"index":"tag"}`, 403, nil)
	call(worker, moderator, "PUT", path, "same-write", writeBody, 403, nil)
	var audits, rawBefore int
	if err := workerStore.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log
		WHERE target = $1 AND action IN ('grant_storage_collection', 'revoke_storage_collection') AND outcome = 'success'`, moderator.ID).Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("grant/revoke audit mismatch: %d %v", audits, err)
	}
	if err := entryStore.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log
		WHERE actor_id = $1 AND action = 'write_storage_object' AND outcome = 'success' AND details::text NOT LIKE '%not-for-audit%'`, moderator.ID).Scan(&rawBefore); err != nil || rawBefore != 1 {
		t.Fatalf("scoped audit leaked value or duplicated write: %d %v", rawBefore, err)
	}
}
