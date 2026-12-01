package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/storage"
)

func (s *Store) searchStorage(ctx context.Context, collection, owner, viewer string, index StorageIndex, query storageQuery) (storageResults, error) {
	query.Index = index.Name
	scope := storageIndexScope{Collection: collection, Owner: owner, Actor: viewer, Viewer: viewer, IncludeSystem: viewer == ""}
	return storage.QueryIndexPage(ctx, s.db, scope, []StorageIndex{index}, query, ErrInvalid)
}

func TestPostgresStorageIndexBackfillAndUpdates(t *testing.T) {
	store := testPostgresStore(t)
	ctx := t.Context()
	collection := StorageCollection{Key: "test-" + rand.Text()}
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), DisplayName: "寻路者", Password: rand.Text()}, Player)
	if err != nil {
		t.Fatal(err)
	}
	write := func(key, revision, raw string) StorageObject {
		t.Helper()
		object, err := store.PutStorageObject(ctx, collection, account.ID, key, revision, json.RawMessage(raw))
		if err != nil {
			t.Fatal(err)
		}
		return object
	}
	first := write("door", "", `{"door":{"angle":1.25},"name":"A"}`)
	write("gate", "", `{"door":{"angle":"1.25"},"name":"a"}`)
	index := StorageIndex{Name: "angle", Path: "door.angle", Kind: "number"}
	name := StorageIndex{Name: "name", Path: "name", Kind: "string"}
	definition := collection
	definition.Indexes = []StorageIndex{index, name}
	if err := store.RegisterIndexes(ctx, definition); err != nil {
		t.Fatal(err)
	}
	write("array", "", `{"door":[{"angle":1.25}]}`)
	write("huge", "", `{"door":{"angle":1e400}}`)
	write("tiny", "", `{"door":{"angle":1e-600}}`)
	search := func(index StorageIndex, query storageQuery) []StorageObject {
		t.Helper()
		result, err := store.searchStorage(ctx, collection.Key, account.ID, "", index, query)
		if err != nil {
			t.Fatal(err)
		}
		return result.Objects
	}
	query := storageQuery{Min: json.RawMessage("1.25"), Max: json.RawMessage("2.0")}
	if rows := search(index, query); len(rows) != 1 || rows[0].Key != first.Key {
		t.Fatalf("backfill or numeric type check failed: %+v", rows)
	}
	if rows := search(index, storageQuery{Value: json.RawMessage(`0`)}); len(rows) != 0 {
		t.Fatalf("tiny numeric index value rounded into a false match: %+v", rows)
	}
	if rows := search(index, storageQuery{Value: json.RawMessage(`1e-600`)}); len(rows) != 1 || rows[0].Key != "tiny" {
		t.Fatalf("tiny numeric index value was lost: %+v", rows)
	}
	if rows := search(index, storageQuery{Value: json.RawMessage(`1e400`)}); len(rows) != 1 || rows[0].Key != "huge" {
		t.Fatalf("large numeric index value was lost: %+v", rows)
	}
	if rows := search(name, storageQuery{Value: json.RawMessage(`"A"`)}); len(rows) != 1 || rows[0].Key != first.Key {
		t.Fatalf("case-sensitive string lookup failed: %+v", rows)
	}
	write(first.Key, first.Revision, `{"door":{"angle":3.5}}`)
	if rows := search(index, query); len(rows) != 0 {
		t.Fatal("the previous numeric value was still searchable")
	}
	if rows := search(name, storageQuery{}); len(rows) != 1 || rows[0].Key != "gate" {
		t.Fatal("removing a JSON field left stale index values")
	}
	definition.Indexes = []StorageIndex{{Name: "angle", Path: "other", Kind: "number"}}
	if err := store.RegisterIndexes(ctx, definition); !errors.Is(err, ErrConflict) {
		t.Fatalf("another host silently redefined a registered index: %v", err)
	}
}
