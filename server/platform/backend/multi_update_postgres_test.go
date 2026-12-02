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
	"testing"
	"time"

	economyapp "github.com/kiroeko/astra-wanderer/server/platform/application/economy"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresMultiUpdateRollsBackAndReplays(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), DisplayName: "Before", Password: rand.Text()}, Player)
	if err != nil {
		t.Fatal(err)
	}
	newCharacter := func(name string) Character {
		t.Helper()
		character, err := store.CreateCharacter(ctx, account.ID, name, "test", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		return character
	}
	first, second := newCharacter("First"), newCharacter("Second")
	if first.ID > second.ID {
		first, second = second, first
	}
	marker := StorageIndex{Name: "marker", Path: "marker", Kind: "string"}
	collection := StorageCollection{Key: "multi-" + rand.Text(), Indexes: []StorageIndex{marker}}
	if err := store.RegisterIndexes(ctx, collection); err != nil {
		t.Fatal(err)
	}
	seed := func(key string) StorageObject {
		t.Helper()
		object, err := store.PutStorageObject(ctx, collection, account.ID, key, "", json.RawMessage(`{"marker":"before"}`))
		if err != nil {
			t.Fatal(err)
		}
		return object
	}
	updated, removed := seed("a"), seed("b")
	newObject := StorageObjectRef{Collection: collection.Key, Owner: account.ID, Key: "c"}
	request := MultiUpdateRequest{
		RequestKey: rand.Text(),
		Profiles:   []AccountDisplayNameUpdate{{AccountID: account.ID, DisplayName: "After"}},
		Writes: []StorageWriteRequest{
			{Collection: collection, Owner: account.ID, Key: updated.Key, Revision: updated.Revision, Value: json.RawMessage(`{"marker":"after"}`)},
			{Collection: collection, Owner: account.ID, Key: newObject.Key, Value: json.RawMessage(`{"marker":"after"}`)},
		},
		Deletes: []StorageDeleteRequest{{StorageObjectRef: StorageObjectRef{Collection: collection.Key, Owner: account.ID, Key: removed.Key}, Revision: removed.Revision}},
		Wallets: []WalletUpdate{
			{CharacterID: first.ID, Currency: GoldCurrency, Delta: 10},
			{CharacterID: first.ID, Currency: "gem", Delta: 7},
			{CharacterID: second.ID, Currency: "gem", Delta: -1},
		},
	}
	if _, err := store.MultiUpdate(ctx, request); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected insufficient balance, got %v", err)
	}
	displayName := func() string {
		t.Helper()
		var name string
		if err := store.db.QueryRowContext(ctx, "SELECT display_name FROM accounts WHERE id = $1", account.ID).Scan(&name); err != nil {
			t.Fatal(err)
		}
		return name
	}
	indexed := func(value string) []StorageObject {
		t.Helper()
		payload, _ := json.Marshal(value)
		objects, err := store.searchStorage(ctx, collection.Key, account.ID, "", marker, storageQuery{Value: payload})
		if err != nil {
			t.Fatal(err)
		}
		return objects.Objects
	}
	checkWallet := func(character Character, wallet WalletAmounts, entries int) {
		t.Helper()
		bag, err := store.Inventory(ctx, account.ID, character.ID)
		if err != nil || !maps.Equal(bag.Currencies, positiveBalances(wallet)) {
			t.Fatalf("wallet %s: %+v, %v", character.ID, bag, err)
		}
		ledger, err := economyapp.ReadLedger(ctx, store.db, character.ID, 0)
		if err != nil || len(ledger) != entries {
			t.Fatalf("ledger %s: %+v, %v", character.ID, ledger, err)
		}
		if entries == 1 && (ledger[0].Source != multiUpdateSource || ledger[0].ReceiptID != request.RequestKey ||
			!maps.Equal(ledger[0].CurrencyDeltas, wallet)) {
			t.Fatalf("ledger does not identify the balance change: %+v", ledger)
		}
	}
	before := indexed("before")
	if displayName() != "Before" || len(before) != 2 || before[0].Revision != updated.Revision || before[1].Revision != removed.Revision ||
		len(indexed("after")) != 0 {
		t.Fatalf("profile, storage, or indices were partially changed: %+v", before)
	}
	checkWallet(first, nil, 0)
	checkWallet(second, nil, 0)
	var receipts int
	if err := store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM multi_update_receipts WHERE request_key = $1", request.RequestKey).
		Scan(&receipts); err != nil || receipts != 0 {
		t.Fatalf("rolled-back request left %d receipts, %v", receipts, err)
	}

	// The failed transaction released the key. Concurrent attempts of the
	// corrected request must observe exactly the same committed response.
	request.Wallets[2].Delta = 3
	type outcome struct {
		result MultiUpdateResult
		err    error
	}
	replies := make(chan outcome, 2)
	start := make(chan struct{})
	for _, target := range []*Store{store, peer} {
		go func() {
			<-start
			result, err := target.MultiUpdate(ctx, request)
			replies <- outcome{result, err}
		}()
	}
	close(start)
	left, right := <-replies, <-replies
	wantWallets := []WalletChange{
		{CharacterID: first.ID, Currency: "gem", Current: 7},
		{CharacterID: first.ID, Currency: GoldCurrency, Current: 10},
		{CharacterID: second.ID, Currency: "gem", Current: 3},
	}
	if left.err != nil || right.err != nil || !slices.Equal(left.result.Writes, right.result.Writes) ||
		!slices.Equal(left.result.Wallets, right.result.Wallets) || len(left.result.Writes) != 2 || !slices.Equal(left.result.Wallets, wantWallets) {
		t.Fatalf("concurrent retries returned different results: %+v, %+v", left, right)
	}
	checkWallet(first, WalletAmounts{GoldCurrency: 10, "gem": 7}, 1)
	checkWallet(second, WalletAmounts{"gem": 3}, 1)
	if displayName() != "After" || len(indexed("before")) != 0 || len(indexed("after")) != 2 {
		t.Fatal("successful combination failed to update records and indices together")
	}
	request.Writes[0].Collection.Validate = func(json.RawMessage) error { return ErrInvalid }
	slices.Reverse(request.Wallets)
	slices.Reverse(request.Writes)
	replayed, err := peer.MultiUpdate(ctx, request)
	if err != nil || !slices.Equal(left.result.Writes, replayed.Writes) || !slices.Equal(left.result.Wallets, replayed.Wallets) {
		t.Fatalf("reordered retry did not replay under a new validation policy: %+v, %v", replayed, err)
	}
	request.Wallets[0].Delta = 4
	if _, err := peer.MultiUpdate(ctx, request); !errors.Is(err, ErrConflict) {
		t.Fatalf("altered combination reused a successful request key: %v", err)
	}
	checkWallet(second, WalletAmounts{"gem": 3}, 1)
}

func TestPostgresMultiUpdateAndNotifyingRoomRewardsShareLockOrder(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), DisplayName: "Before", Password: rand.Text()}, Player)
	if err != nil {
		t.Fatal(err)
	}
	character, err := store.CreateCharacter(ctx, account.ID, "First", "test", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	const count = 12
	start, finished := make(chan struct{}), make(chan error, 2)
	go func() {
		<-start
		for i := range count {
			_, err := store.MultiUpdate(ctx, MultiUpdateRequest{
				RequestKey: fmt.Sprintf("%s.%d", account.ID, i),
				Profiles:   []AccountDisplayNameUpdate{{AccountID: account.ID, DisplayName: "After"}},
				Wallets:    []WalletUpdate{{CharacterID: character.ID, Currency: GoldCurrency, Delta: 1}},
			})
			if err != nil {
				finished <- err
				return
			}
		}
		finished <- nil
	}()
	go func() {
		<-start
		for i := range count {
			err := peer.ApplyRoomReward(ctx, RoomReward{
				ID: rand.Text(), Source: "test", NotificationKind: "test-reward", Room: "test",
				Epoch: 1, Tick: uint64(i + 1), Mode: "test", Characters: []string{character.ID},
				Gold: 2, OccurredAt: time.Now(),
			})
			if err != nil {
				finished <- err
				return
			}
		}
		finished <- nil
	}()
	close(start)
	for range 2 {
		if err := <-finished; err != nil {
			t.Error(err)
		}
	}
	wallet, err := store.Inventory(ctx, account.ID, character.ID)
	if err != nil || wallet.Currencies[GoldCurrency] != count*3 {
		t.Fatalf("combined wallet returned %+v, %v", wallet, err)
	}
	notes, err := store.Inbox.List(ctx, account.ID, 0, false)
	if err != nil || len(notes) != count {
		t.Fatalf("reward notifications returned %d records, %v", len(notes), err)
	}
}

func TestPostgresMultiUpdateReplaysReceiptWhenTargetPurgesAfterPreflight(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	target := accountPurgeTestCharacter(t, store, "Departing")
	survivor := accountPurgeTestCharacter(t, store, "Remaining")
	collection := StorageCollection{Key: "multi-purge-" + rand.Text()}
	operation := MultiUpdateRequest{
		RequestKey: rand.Text(),
		Writes:     []StorageWriteRequest{{Collection: collection, Owner: target.AccountID, Key: "save", Value: json.RawMessage(`{}`)}},
		Wallets: []WalletUpdate{
			{CharacterID: target.ID, Currency: "gem", Delta: 3},
			{CharacterID: survivor.ID, Currency: "gem", Delta: 5},
		},
	}
	preflight, resume := make(chan struct{}), make(chan struct{})
	retry := operation
	retry.Writes = slices.Clone(operation.Writes)
	retry.Writes[0].Collection.Validate = func(json.RawMessage) error {
		close(preflight)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-resume:
			return nil
		}
	}
	result := make(chan error, 1)
	go func() {
		got, err := peer.MultiUpdate(ctx, retry)
		want := []WalletChange{{CharacterID: survivor.ID, Currency: "gem", Current: 5}}
		if err == nil && (!slices.Equal(got.Wallets, want) || len(got.Writes) != 0) {
			err = fmt.Errorf("replay did not return the scrubbed receipt: %+v", got)
		}
		result <- err
	}()
	select {
	case <-preflight:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := store.MultiUpdate(ctx, operation); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE accounts SET deletion_requested_at = statement_timestamp() WHERE id = $1`, target.AccountID); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.MultiUpdate(ctx, MultiUpdateRequest{RequestKey: rand.Text(), Wallets: operation.Wallets}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a new batch modified an account pending deletion: %v", err)
	}
	_, err := InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, store.accountDeletion(nil, nil).PurgeTx(ctx, tx, target.AccountID)
	})
	if err != nil {
		t.Fatal(err)
	}
	close(resume)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}
