package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPostgresOperatorStorageMutations(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	otherAdmin := roomTestSession(t, ctx, store, Admin, "operator")
	readOnly := roomTestSession(t, ctx, store, Operator, "operator")
	adminGame := roomTestSession(t, ctx, store, Admin, "game")
	owner := roomTestSession(t, ctx, store, Player, "game")
	collection := operatorStorageFixtureCollection()
	first, second := operatorStorageWriteTestHost(t, store, collection), operatorStorageWriteTestHost(t, peer, collection)
	ref := StorageObjectRef{Collection: collection.Key, Owner: owner.ID, Key: "fixture"}
	path := "/v1/admin/storage/objects/" + ref.Collection + "/" + ref.Owner + "/" + ref.Key
	const create = `{"revision":"","value":{"tag":"original","record":"private-player-state"},
		"reason":"核对初始资料","policy":{"read_access":2,"server_write_only":true}}`
	send := func(host *API, actor Session, method, key, body string) *httptest.ResponseRecorder {
		return operatorStorageWriteTestRequest(ctx, host, actor.AccessToken, method, path, key, body)
	}
	operatorStorageStatus(t, send(first, Session{}, "PUT", "create", create), 401)
	operatorStorageStatus(t, send(first, readOnly, "PUT", "create", create), 403)
	operatorStorageStatus(t, send(first, adminGame, "PUT", "create", create), 403)
	operatorStorageStatus(t, send(first, admin, "PUT", "", create), 400)
	operatorStorageStatus(t, send(first, admin, "PUT", "create", `{"value":{},"reason":"修正"}`), 400)
	operatorStorageStatus(t, send(first, admin, "PUT", "create", `{"revision":"","value":{},"reason":"   "}`), 400)
	operatorStorageStatus(t, send(first, admin, "PUT", "create", `{"revision":"","value":{},"reason":"修正","policy":{"read_access":2}}`), 400)
	oversized := fmt.Sprintf(`{"revision":"","value":{},"reason":%q}`, strings.Repeat("改", 161))
	operatorStorageStatus(t, send(first, admin, "PUT", "create", oversized), 400)

	created := operatorStorageTestReceipt(t, send(first, admin, "PUT", "create", create))
	if created.StorageObjectRef != ref || !validObjectRevision(created.Revision) {
		t.Fatalf("incorrect write receipt: %+v", created)
	}
	if replay := operatorStorageTestReceipt(t, send(second, admin, "PUT", "create", create)); replay != created {
		t.Fatalf("wrong replayed receipt: %+v, expected %+v", replay, created)
	}
	operatorStorageStatus(t, send(second, admin, "PUT", "another-create", create), 409)
	operatorStorageStatus(t, send(second, admin, "PUT", "create", strings.Replace(create, "original", "different", 1)), 409)
	if previous := operatorStorageTestReceipt(t, send(second, otherAdmin, "PUT", "create", operatorStorageTestUpdate(created.Revision, "other"))); previous.Revision == created.Revision {
		t.Fatal("request keys must be scoped to the acting admin")
	}
	object, err := peer.ReadObject(ctx, ref.Collection, ref.Owner, ref.Key, "")
	if err != nil || !object.Policy.ServerWriteOnly || object.Policy.Read != StorageReadServer {
		t.Fatalf("write did not persist the requested object policy: %+v (%v)", object, err)
	}

	edit := operatorStorageTestUpdate(object.Revision, "edited")
	updates := make(chan *httptest.ResponseRecorder, 2)
	start := make(chan struct{})
	for _, host := range []*API{first, second} {
		go func() {
			<-start
			updates <- send(host, admin, "PUT", "edit", edit)
		}()
	}
	close(start)
	edited := operatorStorageTestReceipt(t, <-updates)
	if replay := operatorStorageTestReceipt(t, <-updates); replay != edited || edited.Revision == object.Revision {
		t.Fatalf("parallel replay failed: %+v, %+v", replay, edited)
	}
	object, err = store.ReadObject(ctx, ref.Collection, ref.Owner, ref.Key, "")
	if err != nil || object.Revision != edited.Revision || object.Policy != (StoragePolicy{Read: StorageReadServer, ServerWriteOnly: true}) {
		t.Fatalf("CAS did not preserve the last policy: %+v (%v)", object, err)
	}
	operatorStorageTestIndex(t, peer, collection, owner.ID, "other", 0)
	operatorStorageTestIndex(t, peer, collection, owner.ID, "edited", 1)

	start = make(chan struct{})
	for i, host := range []*API{first, second} {
		go func() {
			<-start
			updates <- send(host, admin, "PUT", fmt.Sprintf("race-%d", i), operatorStorageTestUpdate(edited.Revision, "raced"))
		}()
	}
	close(start)
	left, right := <-updates, <-updates
	if right.Code == http.StatusOK {
		left, right = right, left
	}
	winner := operatorStorageTestReceipt(t, left)
	operatorStorageStatus(t, right, 409)

	remove := fmt.Sprintf(`{"revision":%q,"reason":"删除测试数据"}`, winner.Revision)
	operatorStorageStatus(t, send(first, readOnly, "DELETE", "remove", remove), 403)
	operatorStorageStatus(t, send(first, admin, "DELETE", "stale", fmt.Sprintf(`{"revision":%q,"reason":"陈旧版本"}`, edited.Revision)), 409)
	operatorStorageStatus(t, send(second, admin, "DELETE", "remove", remove), 204)
	operatorStorageTestIndex(t, store, collection, owner.ID, "raced", 0)
	operatorStorageStatus(t, send(first, admin, "DELETE", "remove", remove), 204)
	recreated := operatorStorageTestReceipt(t, send(first, admin, "PUT", "recreate", create))
	if recreated.Revision == created.Revision {
		t.Fatal("recreating a key reused an old revision")
	}
	if replay := operatorStorageTestReceipt(t, send(second, admin, "PUT", "create", create)); replay != created {
		t.Fatalf("old write replay did not retain its original receipt: %+v", replay)
	}
	operatorStorageStatus(t, send(second, admin, "DELETE", "remove", remove), 204)
	operatorStorageStatus(t, send(first, admin, "PUT", "remove", operatorStorageTestUpdate(recreated.Revision, "duplicate")), 409)
	object, err = peer.ReadObject(ctx, ref.Collection, ref.Owner, ref.Key, "")
	if err != nil || object.Revision != recreated.Revision {
		t.Fatalf("replaying an old deletion mutated the recreated object: %+v (%v)", object, err)
	}

	rows, err := peer.db.QueryContext(ctx, `SELECT action, target, details FROM audit_log WHERE actor_id = $1 AND outcome = 'success' ORDER BY id`, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var audited int
	for rows.Next() {
		var action, target string
		var raw []byte
		if err := rows.Scan(&action, &target, &raw); err != nil {
			t.Fatal(err)
		}
		var details operatorStorageAudit
		if err := json.Unmarshal(raw, &details); err != nil || target != owner.ID || details.StorageObjectRef != ref || details.Reason == "" || details.RequestKey == "" ||
			action != operatorStorageWrite && action != operatorStorageDelete || strings.Contains(string(raw), "private-player-state") {
			t.Fatalf("invalid or sensitive audit event: %s %s %s (%v)", action, target, raw, err)
		}
		audited++
	}
	if err := rows.Err(); err != nil || audited != 5 {
		t.Fatalf("found %d committed mutation audits (want 5): %v", audited, err)
	}
}

func TestPostgresOperatorStorageAuditRollback(t *testing.T) {
	store := testPostgresStore(t)
	ctx := t.Context()
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	owner := roomTestSession(t, ctx, store, Player, "game")
	collection := operatorStorageFixtureCollection()
	host := operatorStorageWriteTestHost(t, store, collection)
	ref := StorageObjectRef{Collection: collection.Key, Owner: owner.ID, Key: "rollback"}
	initial, err := store.PutStorageObject(ctx, collection, ref.Owner, ref.Key, "", json.RawMessage(`{"tag":"original"}`))
	if err != nil {
		t.Fatal(err)
	}
	// IDs consist of ASCII keys. Only this case's administrator fails the audit.
	constraint := "operator_storage_fail_" + strings.ToLower(rand.Text())
	alter := fmt.Sprintf(`ALTER TABLE audit_log ADD CONSTRAINT %s CHECK (actor_id <> '%s')`, constraint, admin.ID)
	if _, err := store.db.ExecContext(ctx, alter); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := store.db.ExecContext(context.Background(), "ALTER TABLE audit_log DROP CONSTRAINT IF EXISTS "+constraint); err != nil {
			t.Errorf("remove test audit constraint: %v", err)
		}
	})

	path := "/v1/admin/storage/objects/" + ref.Collection + "/" + ref.Owner + "/" + ref.Key
	update := operatorStorageTestUpdate(initial.Revision, "changed")
	remove := fmt.Sprintf(`{"revision":%q,"reason":"检查删除的事务回滚"}`, initial.Revision)
	operatorStorageStatus(t, operatorStorageWriteTestRequest(ctx, host, admin.AccessToken, "PUT", path, "write", update), 500)
	operatorStorageStatus(t, operatorStorageWriteTestRequest(ctx, host, admin.AccessToken, "DELETE", path, "remove", remove), 500)
	persisted, err := store.ReadObject(ctx, ref.Collection, ref.Owner, ref.Key, "")
	if err != nil || persisted.Revision != initial.Revision || !strings.Contains(string(persisted.Value), "original") {
		t.Fatalf("audit failure left a storage mutation: %+v (%v)", persisted, err)
	}
	var receipts int
	if err := store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM operator_storage_receipts WHERE actor_id = $1", admin.ID).Scan(&receipts); err != nil || receipts != 0 {
		t.Fatalf("audit failure left a receipt: %d (%v)", receipts, err)
	}
	operatorStorageTestIndex(t, store, collection, owner.ID, "original", 1)
	operatorStorageTestIndex(t, store, collection, owner.ID, "changed", 0)

	if _, err := store.db.ExecContext(ctx, "ALTER TABLE audit_log DROP CONSTRAINT "+constraint); err != nil {
		t.Fatal(err)
	}
	receipt := operatorStorageTestReceipt(t, operatorStorageWriteTestRequest(ctx, host, admin.AccessToken, "PUT", path, "write", update))
	if receipt.Revision == initial.Revision {
		t.Fatal("retry after rollback did not update the original revision")
	}
}

func operatorStorageFixtureCollection() StorageCollection {
	return StorageCollection{Key: "operator-storage-" + rand.Text(),
		Indexes: []StorageIndex{{Name: "tag", Path: "tag", Kind: "string"}}}
}

func operatorStorageWriteTestHost(t *testing.T, store *Store, collection StorageCollection) *API {
	t.Helper()
	host, err := NewAPI(store, &Rooms{}, APIOptions{
		Templates:   []CharacterTemplate{{Key: "idle", Name: "Idle", Initial: json.RawMessage(`{}`)}},
		Collections: []StorageCollection{collection},
	})
	if err != nil {
		t.Fatal(err)
	}
	prepareTestPersistence(t, host)
	return host
}

func operatorStorageWriteTestRequest(ctx context.Context, host *API, token, method, path, requestKey, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if requestKey != "" {
		request.Header.Set("Idempotency-Key", requestKey)
	}
	response := httptest.NewRecorder()
	host.ServeHTTP(response, request)
	return response
}

func operatorStorageStatus(t *testing.T, response *httptest.ResponseRecorder, want int) {
	t.Helper()
	if response.Code != want {
		t.Fatalf("HTTP %d, want %d: %s", response.Code, want, response.Body)
	}
}

func operatorStorageTestReceipt(t *testing.T, response *httptest.ResponseRecorder) operatorStorageReceipt {
	t.Helper()
	operatorStorageStatus(t, response, http.StatusOK)
	var receipt operatorStorageReceipt
	if err := json.Unmarshal(response.Body.Bytes(), &receipt); err != nil {
		t.Fatal(err)
	}
	return receipt
}

func operatorStorageTestUpdate(revision, tag string) string {
	return fmt.Sprintf(`{"revision":%q,"value":{"tag":%q},"reason":"核对并修正资料"}`, revision, tag)
}

func operatorStorageTestIndex(t *testing.T, store *Store, collection StorageCollection, owner, value string, want int) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	result, err := store.searchStorage(t.Context(), collection.Key, owner, "", collection.Indexes[0], storageQuery{Value: raw})
	if err != nil || len(result.Objects) != want {
		t.Fatalf("index query for %q returned %d records (want %d): %v", value, len(result.Objects), want, err)
	}
}
