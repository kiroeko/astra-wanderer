package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"
)

func TestPostgresAccountImportRestoresOwnedStateAndLedger(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	createAccount := func() string {
		t.Helper()
		account, err := store.CreateAccount(ctx, strings.ToLower(rand.Text())+"@example.test", "Import test", rand.Text(), Player)
		if err != nil {
			t.Fatal(err)
		}
		return account.ID
	}
	createCharacter := func(owner, name string) Character {
		t.Helper()
		character, err := store.CreateCharacter(ctx, owner, name, "fixture", json.RawMessage(`{"level":1}`))
		if err != nil {
			t.Fatal(err)
		}
		return character
	}
	target, source := createAccount(), createAccount()
	match := createCharacter(target, "Café")
	keep := createCharacter(target, "Keep")
	sourceMatch := createCharacter(source, "CAFE")
	remap := createCharacter(source, "New")

	collection := StorageCollection{
		Key:     "import-" + strings.ToLower(rand.Text()),
		Indexes: []StorageIndex{{Name: "tag", Kind: "string", Path: "tag"}},
	}
	collections := map[string]StorageCollection{collection.Key: collection}
	if err := store.registerStorageIndexes(ctx, collection); err != nil {
		t.Fatal(err)
	}
	saveObject := func(owner, key string) StorageObject {
		t.Helper()
		object, err := store.PutStorageObject(ctx, collection, owner, key, "", json.RawMessage(`{"tag":"previous"}`))
		if err != nil {
			t.Fatal(err)
		}
		return object
	}
	old := saveObject(target, "replace")
	saveObject(target, "remove")
	saveObject(source, "replace")
	_, err := InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
		for _, character := range []string{match.ID, sourceMatch.ID} {
			if err := addGold(ctx, tx, character, 70); err != nil {
				return struct{}{}, err
			}
			for _, stack := range []ItemStack{{Key: "increase", Quantity: 7}, {Key: "remove", Quantity: 4}} {
				if err := AddItem(ctx, tx, character, stack); err != nil {
					return struct{}{}, err
				}
			}
			if err := RecordAssets(ctx, tx, character, "fixture", "starting-balances", 70, ItemStack{Key: "increase", Quantity: 7}); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	restoreID := rand.Text()
	plan := accountImportPlan{
		SourceAccount: source,
		Characters: []accountImportCharacter{
			{ID: sourceMatch.ID, Name: sourceMatch.Name, Template: "fixture", Save: json.RawMessage(`{"format_version":1,"data":{"level":2}}`)},
			{ID: remap.ID, Name: remap.Name, Template: "fixture", Save: json.RawMessage(`{"format_version":1,"data":{"level":3}}`)},
		},
		Storage: []StorageWriteRequest{{Collection: collection, Owner: source, Key: "replace", Revision: old.Revision,
			Value: json.RawMessage(`{"tag":"portable"}`), Policy: &StoragePolicy{Read: StorageReadOwner, ServerWriteOnly: true}}},
		Wallets: map[string]int64{sourceMatch.ID: 20},
		Items:   map[string]map[string]int64{sourceMatch.ID: {"increase": 9, "new": 3, "remove": 0}},
	}
	apply := func(plan accountImportPlan, id string) (map[string]string, error) {
		t.Helper()
		return InTx(ctx, store, func(tx *sql.Tx) (map[string]string, error) {
			if err := lockAccountImportStorage(ctx, tx, collections); err != nil {
				return nil, err
			}
			if err := lockAccounts(ctx, tx, target); err != nil {
				return nil, err
			}
			if err := checkAccountImportStorage(ctx, tx, target, collections); err != nil {
				return nil, err
			}
			return applyAccountImport(ctx, tx, target, id, plan)
		})
	}
	mapping, err := apply(plan, restoreID)
	if err != nil {
		t.Fatal(err)
	}
	if mapping[sourceMatch.ID] != match.ID || mapping[remap.ID] == "" || mapping[remap.ID] == remap.ID {
		t.Fatalf("incorrect owned-name match or reused foreign ID: %v", mapping)
	}
	updated, err := store.Character(ctx, target, match.ID)
	if err != nil || updated.Name != match.Name || updated.Revision != match.Revision+1 || string(updated.Save.Data) != `{"level": 2}` {
		t.Fatalf("saved character was not replaced in place with a new revision: %+v, %v", updated, err)
	}
	kept, err := store.Character(ctx, target, keep.ID)
	if err != nil || kept.Revision != keep.Revision {
		t.Fatalf("unlisted target character changed: %+v, %v", kept, err)
	}
	if err := store.SaveCharacter(ctx, target, match.ID, match.Revision, json.RawMessage(`{"level":99}`)); !errors.Is(err, ErrConflict) {
		t.Fatalf("old save writer can overwrite import: %v", err)
	}

	replacement, err := store.storageObject(ctx, collection.Key, target, "replace", "")
	if err != nil || replacement.Owner != target || replacement.Revision == old.Revision || replacement.Policy != *plan.Storage[0].Policy {
		t.Fatalf("storage replacement did not use target owner, policy and fresh revision: %+v, %v", replacement, err)
	}
	result, err := store.searchStorage(ctx, collection.Key, target, target, StorageIndex{Name: "tag", Kind: "string"},
		storageQuery{Value: json.RawMessage(`"portable"`)})
	if err != nil || len(result.Objects) != 1 || result.Objects[0].Revision != replacement.Revision {
		t.Fatalf("new storage index value missing: %+v, %v", result, err)
	}
	if _, err := store.storageObject(ctx, collection.Key, target, "remove", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("omitted storage was not removed: %v", err)
	}
	sourceObject, err := store.storageObject(ctx, collection.Key, source, "replace", "")
	if err != nil || string(sourceObject.Value) != `{"tag": "previous"}` {
		t.Fatalf("restore wrote to source storage: %+v, %v", sourceObject, err)
	}
	inventory, err := store.Inventory(ctx, target, match.ID)
	if err != nil || inventory.Gold != 20 || len(inventory.Items) != 2 {
		t.Fatalf("incorrect absolute asset balances: %+v, %v", inventory, err)
	}
	ledger, err := assetHistory(ctx, store.db, match.ID, 0)
	if err != nil || len(ledger) != 5 {
		t.Fatalf("target ledger lost prior entries or omitted import deltas: %+v, %v", ledger, err)
	}
	deltas := make(map[string]int64)
	for _, change := range ledger {
		if change.Source == accountImportAssetSource {
			deltas[change.Item.Key] = change.GoldDelta + change.Item.Quantity
		}
	}
	if !maps.Equal(deltas, map[string]int64{"": -50, "increase": 2, "remove": -4, "new": 3}) {
		t.Fatalf("unexpected asset import deltas: %v", deltas)
	}

	// The ledger collision comes after the character, storage and wallet
	// writes. The parent transaction must roll all three back.
	plan.Wallets[sourceMatch.ID] = 90
	plan.Storage = nil
	if _, err := apply(plan, restoreID); SQLState(err) != "23505" {
		t.Fatalf("expected late ledger conflict, got %v", err)
	}
	after, err := store.Character(ctx, target, match.ID)
	if err != nil || after.Revision != updated.Revision {
		t.Fatalf("failed import advanced the character revision: %+v, %v", after, err)
	}
	stillStored, err := store.storageObject(ctx, collection.Key, target, "replace", "")
	if err != nil || stillStored.Revision != replacement.Revision {
		t.Fatalf("failed import changed owned storage: %+v, %v", stillStored, err)
	}
	inventory, err = store.Inventory(ctx, target, match.ID)
	if err != nil || inventory.Gold != 20 {
		t.Fatalf("failed import changed wallet: %+v, %v", inventory, err)
	}
	if _, err := apply(accountImportPlan{}, rand.Text()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.storageObject(ctx, collection.Key, target, "replace", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty archive did not replace the target's owned storage: %v", err)
	}
}
