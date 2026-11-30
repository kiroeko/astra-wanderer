package storage

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

type RestoreCollections struct {
	tx   *sql.Tx
	keys []string
}

// LockRestoreCollectionsTx keeps index definitions stable until restore ends.
// Acquire it before the match gate and account locks.
func LockRestoreCollectionsTx(ctx context.Context, tx *sql.Tx, collections []string) (RestoreCollections, error) {
	if tx == nil {
		return RestoreCollections{}, ErrInvalid
	}
	ordered := slices.Clone(collections)
	slices.Sort(ordered)
	ordered = slices.Compact(ordered)
	for _, key := range ordered {
		if !keys.Valid(key, 64) {
			return RestoreCollections{}, ErrInvalid
		}
		if err := LockScopeTx(ctx, tx, key, false); err != nil {
			return RestoreCollections{}, err
		}
	}
	return RestoreCollections{tx, ordered}, nil
}

// RestoreAccount replaces the owned objects and their index projections. It
// rejects existing data outside the admitted collections before deleting it.
func (w RestoreCollections) RestoreAccount(ctx context.Context, owner string, writes []StorageWriteRequest) error {
	if w.tx == nil || !keys.Valid(owner, 64) {
		return ErrInvalid
	}
	for _, input := range writes {
		if _, found := slices.BinarySearch(w.keys, input.Collection.Key); !found || !input.ObjectRef().Valid() || !ValidWrite(input) {
			return ErrInvalid
		}
	}
	if err := lockAccounts(ctx, w.tx, owner); err != nil {
		return err
	}
	var unknown bool
	if err := w.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM storage_objects WHERE owner_id = $1
		AND NOT COALESCE(collection_key = ANY($2::varchar[]), FALSE))`, owner, w.keys).Scan(&unknown); err != nil {
		return err
	}
	if unknown {
		return ErrConflict
	}
	err := replaceAccountObjects(ctx, w.tx, owner, writes)
	switch postgres.SQLState(err) {
	case "22P05", "22003":
		return ErrInvalid
	default:
		return postgres.DuplicateRecord(err)
	}
}

func replaceAccountObjects(ctx context.Context, tx *sql.Tx, target string, writes []StorageWriteRequest) error {
	if _, err := tx.ExecContext(ctx, `WITH locked AS MATERIALIZED (
		SELECT collection_key, object_key FROM storage_objects WHERE owner_id = $1
		ORDER BY collection_key, object_key FOR UPDATE
	) DELETE FROM storage_objects o USING locked
		WHERE o.owner_id = $1 AND o.collection_key = locked.collection_key AND o.object_key = locked.object_key`, target); err != nil {
		return err
	}
	if len(writes) == 0 {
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
	objects := make([]restoredObject, 0, len(writes))
	for _, object := range writes {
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
			read_access smallint, server_write_only boolean)`, target, Format, encoded)
	if err != nil {
		return err
	}
	return projectStorageIndex(ctx, tx, "o.owner_id = $1", target)
}
