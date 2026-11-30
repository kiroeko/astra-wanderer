package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/kiroeko/astra-wanderer/server/platform/application/accountrestore"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/storage"
)

func TestStorageIndexFilterValidation(t *testing.T) {
	for _, test := range []struct {
		path, op, operand string
		valid             bool
	}{
		{"outer.flag", "eq", `true`, true},
		{"outer.flag", "eq", `null`, true},
		{"outer.flag", "eq", `"true"`, true},
		{"score", "gte", `9007199254740993`, true},
		{"score", "lt", `-1.2e-5`, true},
		{"outer.flag", "exists", "", true},
		{"outer.flag", "exists", `null`, false},
		{"outer.flag", "eq", "", false},
		{"outer.flag", "eq", `{"unexpected":true}`, false},
		{"outer.flag", "eq", `[true]`, false},
		{"outer.flag", "regex", `".*"`, false},
		{"outer.flag", "lt", `"25"`, false},
		{"outer.flag", "lte", `true`, false},
		{"outer.flag", "gt", `null`, false},
		{"outer.flag", "eq", `NaN`, false},
		{"outer.flag", "eq", `1e100000`, false},
		{"outer.flag", "eq", strings.Repeat("1", maxStorageIndexFilterNumberDigits+1), false},
		{"outer.*", "exists", "", false},
		{"outer[0].flag", "exists", "", false},
		{"outer..flag", "exists", "", false},
		{"a.b.c.d.e.f.g.h.i", "exists", "", false},
		{`outer.".flag`, "exists", "", false},
	} {
		index := StorageIndex{Name: "tag", Path: "tag", Kind: "string",
			Filter: []StorageIndexFilter{{Path: test.path, Op: test.op, Value: json.RawMessage(test.operand)}}}
		err := ValidateStorageIndexes([]StorageIndex{index})
		if test.valid && err != nil || !test.valid && !errors.Is(err, ErrInvalid) {
			t.Fatalf("filter %+v was validated incorrectly: %v", index.Filter, err)
		}
	}
	index := StorageIndex{Name: "tag", Path: "tag", Kind: "string"}
	for i := range maxStorageIndexFilters + 1 {
		index.Filter = append(index.Filter, StorageIndexFilter{Path: fmt.Sprintf("key%d", i), Op: "exists"})
	}
	if err := ValidateStorageIndexes([]StorageIndex{index}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("accepted too many rules: %v", err)
	}
	index.Filter = append(index.Filter[:1], index.Filter[0])
	if err := ValidateStorageIndexes([]StorageIndex{index}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("accepted repeated operations on a path: %v", err)
	}
}

func TestStorageIndexMetadataFilterValidation(t *testing.T) {
	for _, fixture := range []struct {
		path, field, op, value string
		allowed                bool
	}{
		{"", "owner_id", "eq", `"account"`, true},
		{"", "key", "exists", "", true},
		{"", "revision", "eq", `"AAAAAAAAAAAAAAAAAAAAAAAAAA"`, true},
		{"", "format_version", "gte", "1", true},
		{"", "read_access", "eq", `"owner"`, true},
		{"", "server_write_only", "eq", "false", true},
		{"owner_id", "owner_id", "eq", `"account"`, false},
		{"", "owner_id", "eq", "5", false},
		{"", "read_access", "eq", "1", false},
		{"", "read_access", "eq", `"anything"`, false},
		{"", "server_write_only", "eq", `"false"`, false},
		{"", "format_version", "eq", `"1"`, false},
		{"", "account_email", "exists", "", false},
	} {
		filter := []StorageIndexFilter{{Path: fixture.path, Field: fixture.field, Op: fixture.op, Value: json.RawMessage(fixture.value)}}
		err := storage.ValidateIndexFilters(filter)
		if fixture.allowed != (err == nil) {
			t.Fatalf("unexpected metadata filter validation for %+v: %v", fixture, err)
		}
	}
}

func TestPostgresStorageIndexMetadataFiltersAcrossHosts(t *testing.T) {
	registrar, writer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	owner := roomTestSession(t, ctx, writer, Player, "game")
	peer := roomTestSession(t, ctx, registrar, Player, "game")
	base := StorageCollection{Key: "index-metadata-" + rand.Text(), PublicRead: true, ClientWritable: true}
	body := json.RawMessage(`{"title":"identical","suggested":true,"owner_id":"pretend","server_write_only":false}`)
	records, err := writer.PutStorageObjects(ctx, []StorageWriteRequest{
		{Collection: base, Owner: owner.ID, Key: "featured", Value: body},
		{Collection: base, Owner: owner.ID, Key: "other", Value: body},
		{Collection: base, Owner: peer.ID, Key: "featured", Value: body},
	})
	if err != nil {
		t.Fatal(err)
	}
	value := func(text string) json.RawMessage {
		result, err := json.Marshal(text)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	collection := base
	collection.Indexes = []StorageIndex{
		{Name: "public-spotlight", Path: "title", Kind: "string", Filter: []StorageIndexFilter{
			{Field: "owner_id", Op: "eq", Value: value(owner.ID)},
			{Field: "key", Op: "eq", Value: value("featured")},
			{Field: "read_access", Op: "eq", Value: value("collection")},
			{Field: "server_write_only", Op: "eq", Value: json.RawMessage("false")},
			{Field: "format_version", Op: "gte", Value: json.RawMessage("1")},
			{Path: "suggested", Op: "eq", Value: json.RawMessage("true")},
		}},
		{Name: "initial-revision", Path: "title", Kind: "string", Filter: []StorageIndexFilter{
			{Field: "revision", Op: "eq", Value: value(records[0].Revision)},
		}},
		{Name: "server-review", Path: "title", Kind: "string", Filter: []StorageIndexFilter{
			{Field: "read_access", Op: "eq", Value: value("server")},
			{Field: "owner_id", Op: "eq", Value: value(owner.ID)},
		}},
	}
	primary := httptest.NewServer(operatorStorageWriteTestHost(t, registrar, collection))
	defer primary.Close()
	list := func(index string, caller Session, shouldSee bool) {
		t.Helper()
		path := "/v1/storage/" + base.Key + "/query?owner_id=*"
		var page storageResults
		roomTestRequest(t, ctx, primary, http.MethodPost, path, caller.AccessToken,
			fmt.Sprintf(`{"index":%q}`, index), http.StatusOK, &page)
		if shouldSee {
			if len(page.Objects) != 1 || page.Objects[0].Owner != owner.ID || page.Objects[0].Key != "featured" {
				t.Fatalf("unexpected projected metadata index: %s %+v", index, page)
			}
		} else if len(page.Objects) != 0 {
			t.Fatalf("private or excluded records appeared: %s %+v", index, page)
		}
	}
	list("public-spotlight", peer, true)
	list("initial-revision", peer, true)
	focus := StorageObjectRef{Collection: collection.Key, Owner: owner.ID, Key: "featured"}
	locked, err := writer.SetStorageObjectPolicy(ctx, focus, records[0].Revision, StoragePolicy{ServerWriteOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	list("public-spotlight", owner, false) // Still visible via raw reads, but outside this index.
	list("initial-revision", owner, false)
	private, err := writer.SetStorageObjectPolicy(ctx, focus, locked.Revision, StoragePolicy{Read: StorageReadServer, ServerWriteOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	list("server-review", owner, false) // Index eligibility does not grant access.
	var reviewed int
	if err := registrar.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM storage_index_values
		WHERE collection_key = $1 AND index_name = 'server-review' AND object_key = 'featured'`, collection.Key).Scan(&reviewed); err != nil || reviewed != 1 {
		t.Fatalf("policy-only write did not project metadata: %d, %v", reviewed, err)
	}
	if _, err := writer.SetStorageObjectPolicy(ctx, focus, records[0].Revision, StoragePolicy{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale revocation allowed metadata to reenter the public index: %v", err)
	}
	if _, err := writer.SetStorageObjectPolicy(ctx, focus, private.Revision, StoragePolicy{}); err != nil {
		t.Fatal(err)
	}
	list("public-spotlight", peer, true)
}

func TestPostgresStorageIndexFiltersAcrossHosts(t *testing.T) {
	registrar, writer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	owner := roomTestSession(t, ctx, writer, Player, "game")
	visitor := roomTestSession(t, ctx, writer, Player, "game")
	admin := roomTestSession(t, ctx, writer, Admin, "operator")
	base := StorageCollection{Key: "index-filter-" + rand.Text(), PublicRead: true, ClientWritable: true}
	writerAPI := operatorStorageWriteTestHost(t, writer, base)
	peer := httptest.NewServer(writerAPI)
	defer peer.Close()

	const eligible = `{"tag":"featured","state":{"eligible":true,"kind":"Active"},"points":9007199254740993,"proof":null}`
	excluded := strings.Replace(eligible, `"eligible":true`, `"eligible":false`, 1)
	document := func(key, value string, policy *StoragePolicy) StorageWriteRequest {
		return StorageWriteRequest{Collection: base, Owner: owner.ID, Key: key, Value: json.RawMessage(value), Policy: policy}
	}
	hidden := &StoragePolicy{Read: StorageReadServer, ServerWriteOnly: true}
	seeded, err := writer.PutStorageObjects(ctx, []StorageWriteRequest{
		document("keep", eligible, nil),
		document("hidden", eligible, hidden),
		document("race", excluded, nil),
		document("z-lower", strings.Replace(eligible, "9007199254740993", "9007199254740992", 1), nil),
		document("z-upper", strings.Replace(eligible, "9007199254740993", "9007199254740994", 1), nil),
		document("z-text", strings.Replace(eligible, "9007199254740993", `"9007199254740993"`, 1), nil),
		document("z-flag", strings.Replace(eligible, "true", `"true"`, 1), nil),
		document("z-case", strings.Replace(eligible, "Active", "active", 1), nil),
		document("z-array", strings.Replace(eligible, `{"eligible":true,"kind":"Active"}`, `[{"eligible":true,"kind":"Active"}]`, 1), nil),
		document("z-missing", strings.Replace(eligible, `,"proof":null`, "", 1), nil),
		document("z-object", strings.Replace(eligible, `"proof":null`, `"proof":{}`, 1), nil),
		document("z-wrong-projection", strings.Replace(eligible, `"featured"`, `["featured"]`, 1), nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	rules := []StorageIndexFilter{
		{Path: "state.eligible", Op: "eq", Value: json.RawMessage("true")},
		{Path: "points", Op: "gte", Value: json.RawMessage("9007199254740993")},
		{Path: "points", Op: "lte", Value: json.RawMessage("9007199254740993")},
		{Path: "points", Op: "lt", Value: json.RawMessage("9007199254740994")},
		{Path: "points", Op: "gt", Value: json.RawMessage("9007199254740992")},
		{Path: "state.kind", Op: "eq", Value: json.RawMessage(`"Active"`)},
		{Path: "proof", Op: "exists"},
	}
	collection := base
	collection.Indexes = []StorageIndex{
		{Name: "featured", Path: "tag", Kind: "string", Filter: rules},
		{Name: "all", Path: "tag", Kind: "string"},
		{Name: "null-proof", Path: "tag", Kind: "string", Filter: []StorageIndexFilter{{Path: "proof", Op: "eq", Value: json.RawMessage("null")}}},
	}
	update := document("race", eligible, nil)
	update.Revision = seeded[2].Revision
	registerStorageFiltersWithWriter(t, ctx, registrar, writer, collection, update)
	primary := httptest.NewServer(operatorStorageWriteTestHost(t, registrar, collection))
	defer primary.Close()
	equivalent := collection
	equivalent.Indexes = slices.Clone(collection.Indexes)
	equivalent.Indexes[0].Filter = slices.Clone(rules)
	equivalent.Indexes[0].Filter[1].Value = json.RawMessage("9007199254740993.0")
	equivalent.Indexes[1].Filter = []StorageIndexFilter{}
	slices.Reverse(equivalent.Indexes[0].Filter)
	if err := writer.RegisterIndexes(ctx, equivalent); err != nil {
		t.Fatalf("equivalent conjunct order and decimal rejected: %v", err)
	}
	equivalent.Indexes[0].Filter[0].Path = "different"
	if err := writer.RegisterIndexes(ctx, equivalent); !errors.Is(err, ErrConflict) {
		t.Fatalf("another host changed the committed filter: %v", err)
	}
	unsafe := base
	unsafe.Indexes = []StorageIndex{
		{Name: "first-in-transaction", Path: "tag", Kind: "string"},
		{Name: "unsafe-operand", Path: "tag", Kind: "string", Filter: []StorageIndexFilter{
			{Path: "tag", Op: "eq", Value: json.RawMessage(`"\u0000"`)},
		}},
	}
	if err := writer.RegisterIndexes(ctx, unsafe); !errors.Is(err, ErrInvalid) {
		t.Fatalf("JSONB-incompatible operand registered: %v", err)
	}
	var count int
	if err := registrar.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM storage_index_definitions WHERE collection_key = $1`,
		base.Key).Scan(&count); err != nil || count != len(collection.Indexes) {
		t.Fatalf("failed registration left a partial definition: %d %v", count, err)
	}

	queryPath := "/v1/storage/" + base.Key + "/query?owner_id=*"
	playerQuery := func(index string) []string {
		t.Helper()
		var result storageResults
		roomTestRequest(t, ctx, primary, http.MethodPost, queryPath, visitor.AccessToken,
			fmt.Sprintf(`{"index":%q}`, index), http.StatusOK, &result)
		names := make([]string, 0, len(result.Objects))
		for _, object := range result.Objects {
			names = append(names, object.Key)
		}
		return names
	}
	assertFeatured := func(want ...string) {
		t.Helper()
		if got := playerQuery("featured"); !slices.Equal(got, want) {
			t.Fatalf("filtered objects %v, want %v", got, want)
		}
	}
	assertFeatured("keep", "race", "z-object")
	if all := playerQuery("all"); len(all) != 10 || slices.Contains(all, "hidden") || !slices.Contains(all, "z-lower") {
		t.Fatalf("filtered index affected the independent index or object ACL: %v", all)
	}
	if nullProof := playerQuery("null-proof"); !slices.Contains(nullProof, "keep") ||
		slices.Contains(nullProof, "z-object") || slices.Contains(nullProof, "z-missing") {
		t.Fatalf("JSON null equality confused null, missing, and a present object: %v", nullProof)
	}
	var trusted struct {
		Objects []operatorStorageRecord `json:"objects"`
	}
	roomTestRequest(t, ctx, peer, http.MethodPost, "/v1/admin/storage/"+base.Key+"/query", admin.AccessToken,
		`{"index":"featured"}`, http.StatusOK, &trusted)
	if len(trusted.Objects) != 4 || trusted.Objects[0].Key != "hidden" {
		t.Fatalf("operator on writer host did not use the durable filtered index: %+v", trusted.Objects)
	}
	var catalog struct {
		Collections []operatorStorageCollection `json:"collections"`
	}
	roomTestRequest(t, ctx, peer, http.MethodGet, "/v1/admin/storage/collections", admin.AccessToken, "", http.StatusOK, &catalog)
	if len(catalog.Collections) != 1 || len(catalog.Collections[0].Indexes) != 3 ||
		len(catalog.Collections[0].Indexes[1].Filter) != len(rules) {
		t.Fatalf("durable filter is absent from the operator catalog: %+v", catalog)
	}
	roomTestRequest(t, ctx, peer, http.MethodPost, queryPath, visitor.AccessToken,
		`{"index":"featured"}`, http.StatusBadRequest, nil) // Local player-route publication stays explicit.
	ref := StorageObjectRef{Collection: base.Key, Owner: owner.ID, Key: "hidden"}
	exposed, err := writer.SetStorageObjectPolicy(ctx, ref, seeded[1].Revision, StoragePolicy{})
	if err != nil {
		t.Fatal(err)
	}
	assertFeatured("hidden", "keep", "race", "z-object")
	if _, err := writer.SetStorageObjectPolicy(ctx, ref, exposed.Revision, *hidden); err != nil {
		t.Fatal(err)
	}
	assertFeatured("keep", "race", "z-object")

	keepPath := "/v1/storage/" + base.Key + "/keep"
	var updated StorageObject
	roomTestRequest(t, ctx, peer, http.MethodPut, keepPath, owner.AccessToken,
		fmt.Sprintf(`{"revision":%q,"value":%s}`, seeded[0].Revision, excluded), http.StatusOK, &updated)
	assertFeatured("race", "z-object")
	replacement := operatorStorageWriteTestRequest(ctx, writerAPI, admin.AccessToken, http.MethodPut,
		"/v1/admin/storage/objects/"+base.Key+"/"+owner.ID+"/keep", rand.Text(),
		fmt.Sprintf(`{"revision":%q,"value":%s,"reason":"Restore eligibility"}`, updated.Revision, eligible))
	receipt := operatorStorageTestReceipt(t, replacement)
	assertFeatured("keep", "race", "z-object")
	roomTestRequest(t, ctx, peer, http.MethodPost, "/v1/storage/batch/write", owner.AccessToken,
		fmt.Sprintf(`{"objects":[{"collection":%q,"key":"keep","revision":%q,"value":%s},
			{"collection":%q,"key":"z-lower","revision":%q,"value":%s}]}`,
			base.Key, receipt.Revision, excluded, base.Key, rand.Text(), eligible), http.StatusConflict, nil)
	assertFeatured("keep", "race", "z-object")
	roomTestRequest(t, ctx, peer, http.MethodDelete, keepPath+"?revision="+receipt.Revision,
		owner.AccessToken, "", http.StatusNoContent, nil)
	assertFeatured("race", "z-object")

	// Import uses one bulk INSERT and the common projection instead of the
	// regular per-object write helper. The writer still has no local indexes.
	if _, err := writer.PutStorageObject(ctx, base, visitor.ID, "old", "", json.RawMessage(eligible)); err != nil {
		t.Fatal(err)
	}
	plan := accountImportPlan{SourceAccount: owner.ID, Storage: []StorageWriteRequest{
		document("restored-featured", eligible, nil), document("restored-excluded", excluded, nil),
	}}
	_, err = InTx(ctx, writer, func(tx *sql.Tx) (map[string]string, error) {
		writer, err := accountrestore.LockCollectionsTx(ctx, tx, []string{base.Key})
		if err != nil {
			return nil, err
		}
		return writer.Restore(ctx, visitor.ID, rand.Text(), GoldCurrency, plan.snapshot())
	})
	if err != nil {
		t.Fatal(err)
	}
	var imported storageResults
	roomTestRequest(t, ctx, primary, http.MethodPost, "/v1/storage/"+base.Key+"/query", visitor.AccessToken,
		`{"index":"featured"}`, http.StatusOK, &imported)
	if len(imported.Objects) != 1 || imported.Objects[0].Key != "restored-featured" {
		t.Fatalf("import did not replace and filter the target index: %+v", imported.Objects)
	}
	var unindexed StorageObject
	roomTestRequest(t, ctx, primary, http.MethodGet, "/v1/storage/"+base.Key+"/restored-excluded",
		visitor.AccessToken, "", http.StatusOK, &unindexed)
	if unindexed.Owner != visitor.ID || unindexed.Key != "restored-excluded" {
		t.Fatalf("filter removed an excluded imported object from storage: %+v", unindexed)
	}
}

func registerStorageFiltersWithWriter(t *testing.T, ctx context.Context, registrar, writer *Store, collection StorageCollection, update StorageWriteRequest) {
	t.Helper()
	prepared, err := storage.PrepareWrite(update)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := writer.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	objects, err := storage.LockBatchTx(ctx, tx, []storage.BatchTarget{{Ref: update.ObjectRef()}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := objects.Put(ctx, prepared); err != nil {
		t.Fatal(err)
	}
	var writerPID int
	if err := tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&writerPID); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- registrar.RegisterIndexes(ctx, collection) }()
	for {
		var waiting bool
		if err := registrar.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE $1 = ANY(pg_blocking_pids(pid)))`, writerPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("registration bypassed the in-flight writer: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}
