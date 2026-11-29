package storage

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
)

// ReplaceAccountObjectsTx restores an account's collections and projections.
// The account importer coordinates collection and owner locks in its transaction.
func ReplaceAccountObjectsTx(ctx context.Context, tx *sql.Tx, target string, writes []StorageWriteRequest) error {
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
