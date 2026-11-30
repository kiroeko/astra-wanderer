// Package accountrestore coordinates restoration of an authorized account snapshot.
package accountrestore

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/application/economy"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/storage"
)

const LedgerSource = "account-import"

type Snapshot struct {
	DisplayName string
	Characters  []characters.RestoreSnapshot
	Objects     []storage.StorageWriteRequest
	SaveSlots   []storage.SaveSlotSnapshot
	Wallets     map[string]assets.WalletAmounts
	Items       map[string]map[string]int64
}

type Writer struct {
	tx          *sql.Tx
	collections storage.RestoreCollections
}

// LockCollectionsTx starts a restore before match, account and character locks.
func LockCollectionsTx(ctx context.Context, tx *sql.Tx, collections []string) (Writer, error) {
	locked, err := storage.LockRestoreCollectionsTx(ctx, tx, collections)
	if err != nil {
		return Writer{}, err
	}
	return Writer{tx, locked}, nil
}

// Restore replaces the snapshot of a single account in the caller's fenced
// transaction. The enclosing operation owns authorization and the import receipt.
func (w Writer) Restore(ctx context.Context, target, restoreID, currency string, snapshot Snapshot) (map[string]string, error) {
	if w.tx == nil || !assets.ValidCurrency(currency) {
		return nil, postgres.ErrInvalid
	}
	slots, err := storage.LockSaveSlotsTx(ctx, w.tx, target)
	if err != nil {
		return nil, err
	}
	mapping, err := characters.RestoreSnapshots(ctx, w.tx, target, snapshot.Characters)
	switch err {
	case characters.ErrInvalid:
		return nil, postgres.ErrInvalid
	case characters.ErrNotFound:
		return nil, postgres.ErrNotFound
	case characters.ErrConflict:
		return nil, postgres.ErrConflict
	case nil:
	default:
		return nil, err
	}
	if err := w.collections.RestoreAccount(ctx, target, snapshot.Objects); err != nil {
		return nil, err
	}
	if err := slots.Restore(ctx, snapshot.SaveSlots); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(snapshot.Characters))
	for _, character := range snapshot.Characters {
		ids = append(ids, mapping[character.ID])
	}
	writers, err := assets.LockCharactersTx(ctx, w.tx, ids)
	if err != nil {
		return nil, err
	}
	for _, character := range snapshot.Characters {
		id := character.ID
		if err := writers.For(mapping[id]).RestoreHoldings(ctx, currency, LedgerSource, restoreID, snapshot.Wallets[id], snapshot.Items[id]); err != nil {
			return nil, economy.AssetError(err)
		}
	}
	return mapping, nil
}
