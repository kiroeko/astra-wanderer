package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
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
	mapping, err := restoreAccountImportCharacters(ctx, tx, target, plan.Characters)
	if err != nil {
		return nil, err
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
		if err := restoreAccountImportItems(ctx, tx, id, restoreID, plan.Items[character.ID]); err != nil {
			return nil, err
		}
	}
	return mapping, nil
}

func restoreAccountImportCharacters(ctx context.Context, tx *sql.Tx, target string,
	characters []accountImportCharacter) (map[string]string, error) {
	mapping := make(map[string]string, len(characters))
	if len(characters) == 0 {
		return mapping, nil
	}
	var count int
	err := tx.QueryRowContext(ctx, `WITH locked AS (
		SELECT id FROM characters WHERE account_id = $1 ORDER BY id FOR UPDATE
	) SELECT COUNT(*) FROM locked`, target).Scan(&count)
	if err != nil {
		return nil, err
	}
	mapped := make(map[string]bool, len(characters))
	for _, character := range characters {
		// Use the character-name collation from PostgreSQL's unique constraint.
		// IDs from another account never become target IDs.
		var id, template string
		err := tx.QueryRowContext(ctx, `SELECT id, template_key FROM characters WHERE account_id = $1
			AND (id = $2 OR name = $3) ORDER BY (id = $2) DESC LIMIT 1`,
			target, character.ID, character.Name).Scan(&id, &template)
		switch {
		case IsMissing(err):
			if count >= maxCharactersPerAccount {
				return nil, ErrConflict
			}
			id = rand.Text()
			_, err = tx.ExecContext(ctx, `INSERT INTO characters (id, account_id, name, template_key, save_data)
				VALUES ($1, $2, $3, $4, $5::jsonb)`, id, target, character.Name, character.Template, []byte(character.Save))
			count++
		case err != nil:
			return nil, err
		default:
			if mapped[id] || template != character.Template {
				return nil, ErrConflict
			}
			// Existing characters keep their name and identity. Advancing the
			// target revision invalidates save writers issued before the import.
			_, err = tx.ExecContext(ctx, `UPDATE characters SET save_data = $2::jsonb,
				save_version = save_version + 1 WHERE id = $1`, id, []byte(character.Save))
		}
		if err != nil {
			return nil, accountImportWriteError(err)
		}
		mapped[id] = true
		mapping[character.ID] = id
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

func restoreAccountImportItems(ctx context.Context, tx *sql.Tx, character, restoreID string, items map[string]int64) error {
	keys := slices.Sorted(maps.Keys(items))
	quantities := make([]int64, len(keys))
	for index, key := range keys {
		quantities[index] = items[key]
	}
	// The character lock protects this snapshot from trades and other economy
	// writers. Remove and upsert disjoint sets and account for each net delta.
	_, err := tx.ExecContext(ctx, `WITH wanted AS (
		SELECT item_key, quantity FROM unnest($4::varchar[], $5::bigint[]) AS archive(item_key, quantity)
		WHERE quantity > 0
	), before AS MATERIALIZED (
		SELECT item_key, quantity FROM item_stacks WHERE character_id = $1
	), removed AS (
		DELETE FROM item_stacks AS stock WHERE character_id = $1
		AND NOT EXISTS (SELECT 1 FROM wanted WHERE wanted.item_key = stock.item_key)
	), restored AS (
		INSERT INTO item_stacks (character_id, item_key, quantity)
		SELECT $1, wanted.item_key, wanted.quantity FROM wanted LEFT JOIN before USING (item_key)
		WHERE before.quantity IS DISTINCT FROM wanted.quantity
		ON CONFLICT (character_id, item_key) DO UPDATE SET quantity = EXCLUDED.quantity
	)
	INSERT INTO asset_ledger (character_id, source, receipt_id, wallet_delta_count, item_key, item_delta)
	SELECT $1, $2, $3 || '/item/' || item_key, 0, item_key,
		COALESCE(wanted.quantity, 0) - COALESCE(before.quantity, 0)
	FROM before FULL JOIN wanted USING (item_key)
	WHERE COALESCE(wanted.quantity, 0) <> COALESCE(before.quantity, 0)
	ORDER BY item_key`, character, accountImportAssetSource, restoreID, keys, quantities)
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
