package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/application/accountrestore"
	economyapp "github.com/kiroeko/astra-wanderer/server/platform/application/economy"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

func TestPostgresAccountImportRestoresOwnedStateAndLedger(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	createAccount := func() string {
		t.Helper()
		account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: "Import test", Password: rand.Text()}, Player)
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
	if err := store.RegisterIndexes(ctx, collection); err != nil {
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
	putSlot := func(owner string, slot int, value string) SaveSlot {
		t.Helper()
		saved, err := store.PutSaveSlot(ctx, owner, slot, "", json.RawMessage(value))
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	oldSlot := putSlot(target, 0, `"before"`)
	putSlot(target, 1, `"remove"`)
	putSlot(source, 63, `["portable",3]`)
	sourceSlot := putSlot(source, 0, `null`)
	_, err := InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
		for _, character := range []string{match.ID, sourceMatch.ID} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO item_stacks (character_id, item_key, quantity) VALUES ($1, 'remove', 4)`, character); err != nil {
				return struct{}{}, err
			}
			balances := WalletAmounts{GoldCurrency: 70, "shard": 4}
			if character == match.ID {
				balances["expired"] = 11
			}
			if err := creditReward(ctx, tx, character, "fixture", "starting-balances",
				balances, ItemStack{Key: "increase", Quantity: 7}); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	archive, err := store.ExportAccount(ctx, source, nil)
	if err != nil {
		t.Fatal(err)
	}
	api := &API{collections: collections, templates: map[string]CharacterTemplate{"fixture": {Key: "fixture"}}}
	exported, _, preview, err := api.describeAccountImport(marshalAccountImportFixture(t, archive))
	if err != nil || len(exported.SaveSlots) != 2 || exported.SaveSlots[0].Slot != 0 || exported.SaveSlots[1].Slot != 63 {
		t.Fatalf("portable slots missing or out of order: %+v (%v)", exported.SaveSlots, err)
	}
	if len(archive.Wallets) != 2 || preview.Wallets != 2 ||
		!maps.Equal(exported.Wallets[sourceMatch.ID], WalletAmounts{GoldCurrency: 70, "shard": 4}) {
		t.Fatalf("named balances were not portable: %s", archive.Wallets)
	}
	var history AssetChange
	if len(archive.AssetLedger) != 1 || json.Unmarshal(archive.AssetLedger[0], &history) != nil ||
		!maps.Equal(history.CurrencyDeltas, exported.Wallets[sourceMatch.ID]) {
		t.Fatalf("export omitted historical currency amounts: %s", archive.AssetLedger)
	}

	restoreID := rand.Text()
	plan := accountImportPlan{
		SourceAccount: source,
		Characters: []characters.RestoreSnapshot{
			{ID: sourceMatch.ID, Name: sourceMatch.Name, Template: "fixture", Save: json.RawMessage(`{"format_version":1,"data":{"level":2}}`)},
			{ID: remap.ID, Name: remap.Name, Template: "fixture", Save: json.RawMessage(`{"format_version":1,"data":{"level":3}}`)},
		},
		Storage: []StorageWriteRequest{{Collection: collection, Owner: source, Key: "replace", Revision: old.Revision,
			Value: json.RawMessage(`{"tag":"portable"}`), Policy: &StoragePolicy{Read: StorageReadOwner, ServerWriteOnly: true}}},
		SaveSlots: exported.SaveSlots,
		Wallets:   map[string]WalletAmounts{sourceMatch.ID: {GoldCurrency: 20, "shard": 9, "new-token": 5}},
		Items:     map[string]map[string]int64{sourceMatch.ID: {"increase": 9, "new": 3, "remove": 0}},
	}
	apply := func(plan accountImportPlan, id string) (map[string]string, error) {
		t.Helper()
		return InTx(ctx, store, func(tx *sql.Tx) (map[string]string, error) {
			writer, err := accountrestore.LockCollectionsTx(ctx, tx, slices.Collect(maps.Keys(collections)))
			if err != nil {
				return nil, err
			}
			return writer.Restore(ctx, target, id, GoldCurrency, plan.snapshot())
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

	replacement, err := store.ReadObject(ctx, collection.Key, target, "replace", "")
	if err != nil || replacement.Owner != target || replacement.Revision == old.Revision || replacement.Policy != *plan.Storage[0].Policy {
		t.Fatalf("storage replacement did not use target owner, policy and fresh revision: %+v, %v", replacement, err)
	}
	result, err := store.searchStorage(ctx, collection.Key, target, target, StorageIndex{Name: "tag", Kind: "string"},
		storageQuery{Value: json.RawMessage(`"portable"`)})
	if err != nil || len(result.Objects) != 1 || result.Objects[0].Revision != replacement.Revision {
		t.Fatalf("new storage index value missing: %+v, %v", result, err)
	}
	if _, err := store.ReadObject(ctx, collection.Key, target, "remove", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("omitted storage was not removed: %v", err)
	}
	sourceObject, err := store.ReadObject(ctx, collection.Key, source, "replace", "")
	if err != nil || string(sourceObject.Value) != `{"tag": "previous"}` {
		t.Fatalf("restore wrote to source storage: %+v, %v", sourceObject, err)
	}
	slot, err := store.ReadSaveSlot(ctx, target, 0)
	if err != nil || slot.Revision == oldSlot.Revision || slot.Revision == sourceSlot.Revision ||
		slot.Revision == "" || string(slot.Value) != `null` {
		t.Fatalf("save slot replacement did not carry the value and assign a fresh revision: %+v (%v)", slot, err)
	}
	if _, err := store.PutSaveSlot(ctx, target, 0, oldSlot.Revision, json.RawMessage(`false`)); !errors.Is(err, ErrConflict) {
		t.Fatalf("old save slot writer can overwrite import: %v", err)
	}
	if _, err := store.ReadSaveSlot(ctx, target, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("omitted save slot was not removed: %v", err)
	}
	addedSlot, err := store.ReadSaveSlot(ctx, target, 63)
	if err != nil || string(addedSlot.Value) != `["portable",3]` {
		t.Fatalf("new save slot did not carry the exported array: %+v (%v)", addedSlot, err)
	}
	inventory, err := store.Inventory(ctx, target, match.ID)
	if err != nil || !maps.Equal(inventory.Currencies, positiveBalances(plan.Wallets[sourceMatch.ID])) || len(inventory.Items) != 2 {
		t.Fatalf("incorrect absolute asset balances: %+v, %v", inventory, err)
	}
	ledger, err := economyapp.ReadLedger(ctx, store.db, match.ID, 0)
	if err != nil || len(ledger) != 5 {
		t.Fatalf("target ledger lost prior entries or omitted import deltas: %+v, %v", ledger, err)
	}
	itemDeltas := make(map[string]int64)
	var walletDeltas WalletAmounts
	for _, change := range ledger {
		if change.Source == accountrestore.LedgerSource {
			if len(change.CurrencyDeltas) != 0 {
				walletDeltas = WalletAmounts(change.CurrencyDeltas)
			} else {
				itemDeltas[change.Item.Key] = change.Item.Quantity
			}
		}
	}
	if !maps.Equal(walletDeltas, WalletAmounts{GoldCurrency: -50, "shard": 5, "expired": -11, "new-token": 5}) ||
		!maps.Equal(itemDeltas, map[string]int64{"increase": 2, "remove": -4, "new": 3}) {
		t.Fatalf("unexpected asset import deltas: wallet=%v, items=%v", walletDeltas, itemDeltas)
	}

	// A conflicting asset receipt is detected after the character, storage and
	// slot writes. The parent transaction must roll them back.
	plan.Wallets[sourceMatch.ID] = WalletAmounts{GoldCurrency: 90, "shard": 6}
	plan.Storage = nil
	plan.SaveSlots = nil
	if _, err := apply(plan, restoreID); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected late ledger conflict, got %v", err)
	}
	after, err := store.Character(ctx, target, match.ID)
	if err != nil || after.Revision != updated.Revision {
		t.Fatalf("failed import advanced the character revision: %+v, %v", after, err)
	}
	stillStored, err := store.ReadObject(ctx, collection.Key, target, "replace", "")
	if err != nil || stillStored.Revision != replacement.Revision {
		t.Fatalf("failed import changed owned storage: %+v, %v", stillStored, err)
	}
	stillSaved, err := store.ReadSaveSlot(ctx, target, 0)
	if err != nil || stillSaved.Revision != slot.Revision || string(stillSaved.Value) != `null` {
		t.Fatalf("failed import changed owned save slot: %+v (%v)", stillSaved, err)
	}
	inventory, err = store.Inventory(ctx, target, match.ID)
	if err != nil || !maps.Equal(inventory.Currencies, positiveBalances(WalletAmounts{GoldCurrency: 20, "shard": 9, "new-token": 5})) {
		t.Fatalf("failed import changed wallet: %+v, %v", inventory, err)
	}
	if _, err := apply(accountImportPlan{}, rand.Text()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadObject(ctx, collection.Key, target, "replace", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty archive did not replace the target's owned storage: %v", err)
	}
	if _, err := store.ReadSaveSlot(ctx, target, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty archive did not clear the target's save slots: %v", err)
	}
	stillSource, err := store.ReadSaveSlot(ctx, source, 0)
	if err != nil || stillSource.Revision != sourceSlot.Revision {
		t.Fatalf("restore changed the source save slot: %+v (%v)", stillSource, err)
	}

	// A complete wallet replacement may contain far more delta lines than
	// either wallet has funded keys, when every non-gold currency changes.
	oldWallet, newWallet := WalletAmounts{GoldCurrency: 20}, WalletAmounts{GoldCurrency: 21}
	for i := 1; i < maxWalletCurrencies; i++ {
		oldWallet[fmt.Sprintf("old-%d", i)] = 1
		newWallet[fmt.Sprintf("new-%d", i)] = 2
	}
	plan = accountImportPlan{Characters: plan.Characters[:1], Wallets: map[string]WalletAmounts{sourceMatch.ID: oldWallet}}
	if _, err := apply(plan, rand.Text()); err != nil {
		t.Fatal(err)
	}
	plan.Wallets[sourceMatch.ID] = newWallet
	if _, err := apply(plan, rand.Text()); err != nil {
		t.Fatal(err)
	}
	balances, err := assets.ReadWallet(ctx, store.db, match.ID)
	if err != nil || !maps.Equal(balances, positiveBalances(newWallet)) {
		t.Fatalf("complete wallet replacement lost new balances or retained old balances: %v (%v)", balances, err)
	}
	ledger, err = economyapp.ReadLedger(ctx, store.db, match.ID, 0)
	if err != nil || len(ledger) == 0 || len(ledger[0].CurrencyDeltas) != 2*maxWalletCurrencies-1 {
		t.Fatalf("complete wallet replacement did not record one event containing all currency differences: %v (%v)", ledger, err)
	}
}
