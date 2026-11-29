package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

const accountImportAssetSource = "account-import"

// Share the collection locks with ordinary writers to keep index definitions
// stable. The account lock and ordered object locks fence the chosen owner.
func lockAccountImportStorage(ctx context.Context, tx *sql.Tx, collections map[string]StorageCollection) error {
	for _, collection := range slices.Sorted(maps.Keys(collections)) {
		if err := lockStorageScope(ctx, tx, collection, false); err != nil {
			return err
		}
	}
	return nil
}

// Check again after locking the account so a stored but unregistered collection
// cannot be lost or modified without holding its collection scope.
func checkAccountImportStorage(ctx context.Context, tx *sql.Tx, target string, collections map[string]StorageCollection) error {
	var unknown bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM storage_objects WHERE owner_id = $1
		AND NOT COALESCE(collection_key = ANY($2::varchar[]), FALSE))`, target, slices.Sorted(maps.Keys(collections))).Scan(&unknown)
	if err != nil {
		return err
	}
	if unknown {
		return ErrConflict
	}
	return nil
}

// The caller holds the account and storage scopes and has fenced active room
// writers. All changes commit together with the operator import receipt.
func applyAccountImport(ctx context.Context, tx *sql.Tx, target, restoreID string, plan accountImportPlan) (map[string]string, error) {
	mapping, err := characters.RestoreSnapshots(ctx, tx, target, plan.Characters)
	if err != nil {
		return nil, characterError(err)
	}
	if err := restoreAccountImportStorage(ctx, tx, target, plan.Storage); err != nil {
		return nil, err
	}
	if err := restoreAccountImportSaveSlots(ctx, tx, target, plan.SaveSlots); err != nil {
		return nil, err
	}
	for _, character := range plan.Characters {
		id := mapping[character.ID]
		if err := restoreAccountImportWallet(ctx, tx, id, restoreID, plan.Wallets[character.ID]); err != nil {
			return nil, err
		}
		if err := assets.ReplaceItemsInTx(ctx, tx, id, accountImportAssetSource, restoreID, plan.Items[character.ID]); err != nil {
			return nil, err
		}
	}
	return mapping, nil
}

func restoreAccountImportStorage(ctx context.Context, tx *sql.Tx, target string, storage []StorageWriteRequest) error {
	if _, err := tx.ExecContext(ctx, `WITH locked AS MATERIALIZED (
		SELECT collection_key, object_key FROM storage_objects WHERE owner_id = $1
		ORDER BY collection_key, object_key FOR UPDATE
	) DELETE FROM storage_objects o USING locked
		WHERE o.owner_id = $1 AND o.collection_key = locked.collection_key AND o.object_key = locked.object_key`, target); err != nil {
		return err
	}
	if len(storage) == 0 {
		return nil
	}
	type restoredObject struct {
		Collection      string            `json:"collection"`
		Key             string            `json:"key"`
		Revision        string            `json:"revision"`
		Value           json.RawMessage   `json:"value"`
		ReadAccess      StorageReadAccess `json:"read_access"`
		ServerWriteOnly bool              `json:"server_write_only"`
	}
	objects := make([]restoredObject, 0, len(storage))
	for _, object := range storage {
		var policy StoragePolicy
		if object.Policy != nil {
			policy = *object.Policy
		}
		objects = append(objects, restoredObject{
			Collection: object.Collection.Key, Key: object.Key, Revision: rand.Text(), Value: object.Value,
			ReadAccess: policy.Read, ServerWriteOnly: policy.ServerWriteOnly,
		})
	}
	encoded, err := json.Marshal(objects)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO storage_objects
		(collection_key, owner_id, object_key, format_version, revision, value_data, read_access, server_write_only)
		SELECT collection, $1, key, $2, revision, value, read_access, server_write_only
		FROM jsonb_to_recordset($3::jsonb) AS archive(collection text, key text, revision text, value jsonb,
			read_access smallint, server_write_only boolean)`, target, storageFormat, encoded)
	if err != nil {
		return accountImportWriteError(err)
	}
	return projectStorageIndex(ctx, tx, "o.owner_id = $1", target)
}

func restoreAccountImportSaveSlots(ctx context.Context, tx *sql.Tx, target string, slots []accountImportSaveSlot) error {
	// The account lock excludes ordinary save writers until replacement commits.
	if _, err := tx.ExecContext(ctx, `DELETE FROM account_save_slots WHERE owner_id = $1`, target); err != nil {
		return err
	}
	for _, slot := range slots {
		if _, err := putSaveSlot(ctx, tx, target, slot.Slot, "", slot.Value); err != nil {
			return err
		}
	}
	return nil
}

func restoreAccountImportWallet(ctx context.Context, tx *sql.Tx, character, restoreID string, wanted WalletAmounts) error {
	previous, err := assets.ReadWallet(ctx, tx, character)
	if err != nil {
		return err
	}
	changes := make(WalletAmounts, len(previous)+len(wanted))
	for currency, balance := range previous {
		if delta := wanted[currency] - balance; delta != 0 {
			changes[currency] = delta
		}
	}
	for currency, balance := range wanted {
		if previous[currency] == 0 {
			changes[currency] = balance
		}
	}
	if len(changes) == 0 {
		return nil
	}
	_, err = applyWalletAndRecord(ctx, tx, character, accountImportAssetSource, restoreID+"/wallet", changes, ItemStack{})
	return err
}

func accountImportWriteError(err error) error {
	switch SQLState(err) {
	case "22P05", "22003":
		return ErrInvalid
	default:
		return DuplicateRecord(err)
	}
}
