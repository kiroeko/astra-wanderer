package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPostgresOperatorStorageImportAcrossHosts(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	moderator := roomTestSession(t, ctx, store, Moderator, "operator")
	owner, other := roomTestSession(t, ctx, store, Player, "game"), roomTestSession(t, ctx, peer, Player, "game")
	base := StorageCollection{Key: "batch-a-" + rand.Text(), PublicRead: true, ClientWritable: true,
		Indexes: []StorageIndex{{Name: "tag", Path: "tag", Kind: "string"}}}
	last := StorageCollection{Key: "batch-z-" + rand.Text()}
	hosts := make([]*API, 2)
	for i, s := range []*Store{store, peer} {
		host, err := NewAPI(s, &Rooms{}, APIOptions{
			Templates:   []CharacterTemplate{{Key: "test", Name: "Test", Initial: json.RawMessage(`{}`)}},
			Collections: []StorageCollection{base, last},
		})
		if err != nil {
			t.Fatal(err)
		}
		prepareTestPersistence(t, host)
		hosts[i] = host
	}
	put := func(s *Store, c StorageCollection, owner, key, revision, value string) StorageObject {
		t.Helper()
		object, err := s.PutStorageObject(ctx, c, owner, key, revision, json.RawMessage(value))
		if err != nil {
			t.Fatal(err)
		}
		return object
	}
	previous := put(store, last, other.ID, "last", "", `{"source":"before"}`)
	const precise = `90071992547409931234567`
	const private = "private-import-body"
	objects := fmt.Sprintf(`[{"collection":%q,"owner_id":%q,"key":"first","value":{"tag":"imported","secret":%q,"points":%s}},
		{"collection":%q,"owner_id":"@system","key":"system","value":{"tag":"imported"}},
		{"collection":%q,"owner_id":%q,"key":"last","value":{"source":"import"},"policy":{"read":"owner","write":"server"}}]`,
		base.Key, owner.ID, private, precise, base.Key, last.Key, other.ID)
	const path = "/v1/admin/storage/import"
	send := func(host int, session Session, endpoint, key string, body storageImportInput) *httptest.ResponseRecorder {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return operatorStorageWriteTestRequest(ctx, hosts[host], session.AccessToken, http.MethodPost, endpoint, key, string(data))
	}
	source := storageImportInput{Version: 1, Objects: json.RawMessage(objects)}
	readPreview := func(host int, actor Session, input storageImportInput) storageImportInput {
		t.Helper()
		response := send(host, actor, path+"/preview", "", input)
		operatorStorageStatus(t, response, http.StatusOK)
		if strings.Contains(response.Body.String(), private) {
			t.Fatal("preview leaked raw storage data")
		}
		var plan storageImportPreview
		if err := json.Unmarshal(response.Body.Bytes(), &plan); err != nil || len(plan.Objects) == 0 || len(plan.Digest) != 64 {
			t.Fatalf("invalid preview: %+v %v", plan, err)
		}
		input.Digest, input.Reason = plan.Digest, "restore selected records"
		for _, object := range plan.Objects {
			input.Revisions = append(input.Revisions, object.Revision)
		}
		return input
	}
	operatorStorageStatus(t, send(0, owner, path+"/preview", "", source), http.StatusForbidden)
	operatorStorageStatus(t, send(0, moderator, path+"/preview", "", source), http.StatusForbidden)
	stale := readPreview(0, admin, source)
	if !slices.Equal(stale.Revisions, []string{"", "", previous.Revision}) {
		t.Fatalf("wrong preview revisions: %v", stale.Revisions)
	}
	changed := put(peer, last, other.ID, "last", previous.Revision, `{"source":"another writer"}`)
	operatorStorageStatus(t, send(1, admin, path, "multi-owner-restore", stale), http.StatusConflict)
	operatorStorageTestIndex(t, peer, base, "*", "imported", 0)
	for _, ref := range []StorageObjectRef{{base.Key, owner.ID, "first"}, {base.Key, SystemStorageOwner, "system"}} {
		if _, err := peer.ReadObject(ctx, ref.Collection, ref.Owner, ref.Key, ""); !errors.Is(err, ErrNotFound) {
			t.Fatalf("a failed final CAS left an earlier object: %+v %v", ref, err)
		}
	}
	input := readPreview(1, admin, source)
	if input.Revisions[2] != changed.Revision {
		t.Fatal("second preview did not observe the newer revision")
	}
	altered := input
	altered.Objects = json.RawMessage(strings.Replace(objects, precise, "10", 1))
	operatorStorageStatus(t, send(1, admin, path, "altered", altered), http.StatusConflict)
	replies := make(chan *httptest.ResponseRecorder, 2)
	start := make(chan struct{})
	for host := range hosts {
		go func() {
			<-start
			replies <- send(host, admin, path, "multi-owner-restore", input)
		}()
	}
	close(start)
	one, two := <-replies, <-replies
	operatorStorageStatus(t, one, http.StatusOK)
	operatorStorageStatus(t, two, http.StatusOK)
	var receipt storageImportReceipt
	if err := json.Unmarshal(one.Body.Bytes(), &receipt); err != nil || one.Body.String() != two.Body.String() || len(receipt.Revisions) != 3 {
		t.Fatalf("parallel replay did not return one common receipt: %s %s %v", one.Body, two.Body, err)
	}
	imported, err := peer.ReadStorageObjects(ctx, []StorageObjectRef{{base.Key, owner.ID, "first"}, {base.Key, SystemStorageOwner, "system"}, {last.Key, other.ID, "last"}})
	if err != nil || len(imported) != 3 || !strings.Contains(string(imported[0].Value), precise) ||
		imported[1].Policy != (StoragePolicy{Read: StorageReadServer, ServerWriteOnly: true}) ||
		imported[2].Policy != (StoragePolicy{Read: StorageReadOwner, ServerWriteOnly: true}) ||
		imported[2].Revision != receipt.Revisions[2] {
		t.Fatalf("invalid committed results: %+v %v", imported, err)
	}
	operatorStorageTestIndex(t, store, base, "*", "imported", 2)
	const byTag = `{"index":"tag","value":"imported"}`
	playerPage := operatorStorageWriteTestRequest(ctx, hosts[1], owner.AccessToken, http.MethodPost,
		"/v1/storage/"+base.Key+"/query?owner_id=*", "", byTag)
	operatorStorageStatus(t, playerPage, http.StatusOK)
	if strings.Contains(playerPage.Body.String(), SystemStorageOwner) || !strings.Contains(playerPage.Body.String(), precise) {
		t.Fatal("player wildcard index exposed a system object or rounded a number")
	}
	operatorStorageStatus(t, operatorStorageWriteTestRequest(ctx, hosts[1], owner.AccessToken, http.MethodGet,
		"/v1/storage/"+base.Key+"/system?owner_id=@system", "", ""), http.StatusBadRequest)
	var audits int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE action = 'import_storage_objects' AND actor_id = $1
		AND details->>'request_key' = 'multi-owner-restore' AND NOT (details::text LIKE $2)`, admin.ID, "%"+private+"%").Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("expected one redacted audit: %d %v", audits, err)
	}
	grant := "/v1/admin/storage/grants/" + moderator.ID + "/" + base.Key
	operatorStorageStatus(t, operatorStorageWriteTestRequest(ctx, hosts[0], admin.AccessToken, http.MethodPut, grant,
		"grant-import-test", `{"reason":"limit access to one collection"}`), http.StatusOK)
	operatorStorageStatus(t, send(0, moderator, path+"/preview", "", source), http.StatusForbidden)
	csv := fmt.Sprintf("collection,owner_id,key,read,write,value\n%s,%s,first,,,\"{\"\"tag\"\":\"\"edited\"\"}\"\n", base.Key, owner.ID)
	csvSource := storageImportInput{Version: 1, CSV: &csv}
	update := readPreview(1, moderator, csvSource)
	operatorStorageStatus(t, send(0, moderator, path, "scoped-import", update), http.StatusOK)
	operatorStorageTestIndex(t, peer, base, owner.ID, "edited", 1)
	operatorStorageStatus(t, operatorStorageWriteTestRequest(ctx, hosts[1], admin.AccessToken, http.MethodDelete, grant,
		"revoke-import-test", `{"reason":"remove collection access"}`), http.StatusOK)
	operatorStorageStatus(t, send(0, moderator, path, "scoped-import", update), http.StatusForbidden)
	bad := storageImportInput{Version: 1, Objects: json.RawMessage(fmt.Sprintf(`[{"collection":%q,"owner_id":"@system","key":"forbidden","value":{},"policy":{"read":"collection","write":"collection"}}]`, base.Key))}
	operatorStorageStatus(t, send(0, admin, path+"/preview", "", bad), http.StatusUnprocessableEntity)
}

func TestPostgresSystemStorageQuotaAcrossHosts(t *testing.T) {
	s, peer := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	collection := StorageCollection{Key: "system-quota-" + rand.Text()}
	inputs := make([]StorageWriteRequest, maxObjectsPerOwner-1)
	for i := range inputs {
		inputs[i] = StorageWriteRequest{Collection: collection, Owner: SystemStorageOwner, Key: fmt.Sprintf("item-%d", i), Value: json.RawMessage(`{}`)}
	}
	if _, err := s.PutStorageObjects(ctx, inputs); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	start := make(chan struct{})
	for i, writer := range []*Store{s, peer} {
		go func() {
			<-start
			_, err := writer.PutStorageObject(ctx, collection, SystemStorageOwner, fmt.Sprintf("race-%d", i), "", json.RawMessage(`{}`))
			results <- err
		}()
	}
	close(start)
	one, two := <-results, <-results
	if two == nil {
		one, two = two, one
	}
	if one != nil || !errors.Is(two, errRateLimited) {
		t.Fatalf("would exceed system owner quota: %v %v", one, two)
	}
}
