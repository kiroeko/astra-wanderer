package storage

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/core/jsondoc"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

type StorageCollection struct {
	Key            string
	PublicRead     bool
	ClientWritable bool
	Indexes        []StorageIndex
	Validate       func(json.RawMessage) error
}

type StorageObject struct {
	Collection    string          `json:"collection"`
	Owner         string          `json:"owner_id"`
	Key           string          `json:"key"`
	FormatVersion uint32          `json:"format_version"`
	Revision      string          `json:"revision"`
	Value         json.RawMessage `json:"value"`
	Policy        StoragePolicy   `json:"-"`
}

type StoragePage struct {
	Objects []StorageObject `json:"objects"`
	NextKey string          `json:"next_key,omitempty"`
}

const Format = 1
const MaxObjectsPerOwner = 64

// SystemStorageOwner is the reserved owner for server-owned collection objects.
// Player HTTP routes accept account IDs only.
const SystemStorageOwner = "@system"

const objectColumns = `collection_key, owner_id, object_key, format_version, revision, value_data, read_access, server_write_only`

func ScanObject(row rowScanner) (StorageObject, error) {
	return scanObjectWithColumns(row)
}

func scanObjectWithColumns(row rowScanner, extra ...any) (StorageObject, error) {
	var object StorageObject
	var value []byte
	columns := append([]any{&object.Collection, &object.Owner, &object.Key, &object.FormatVersion, &object.Revision, &value,
		&object.Policy.Read, &object.Policy.ServerWriteOnly}, extra...)
	err := row.Scan(columns...)
	if postgres.IsMissing(err) {
		return StorageObject{}, ErrNotFound
	}
	if err == nil && object.FormatVersion != Format {
		return StorageObject{}, errors.New("unsupported storage object format")
	}
	object.Value = value
	return object, err
}

func (s Repository) ReadObject(ctx context.Context, collection, owner, key, viewer string) (StorageObject, error) {
	return ScanObject(s.db.QueryRowContext(ctx, `SELECT `+objectColumns+` FROM storage_objects o
		WHERE collection_key = $2 AND owner_id = $3 AND object_key = $4 AND `+storageVisible, viewer, collection, owner, key))
}

func (s Repository) ListObjects(ctx context.Context, collection, owner, after, viewer string, limit int) (StoragePage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+objectColumns+` FROM storage_objects o
		WHERE collection_key = $2 AND owner_id = $3 AND object_key > $4 AND `+storageVisible+` ORDER BY object_key LIMIT $5`,
		viewer, collection, owner, after, limit+1)
	if err != nil {
		return StoragePage{}, err
	}
	defer rows.Close()
	page := StoragePage{Objects: make([]StorageObject, 0, limit)}
	for rows.Next() {
		object, err := ScanObject(rows)
		if err != nil {
			return StoragePage{}, err
		}
		if len(page.Objects) == limit {
			page.NextKey = page.Objects[limit-1].Key
			break
		}
		page.Objects = append(page.Objects, object)
	}
	return page, rows.Err()
}

// PutStorageObject stores a collection value. An empty revision means create.
// New versions receive fresh tokens, including after deleting and reusing a key.
func (s Repository) PutStorageObject(ctx context.Context, collection StorageCollection, owner, key, revision string,
	value json.RawMessage) (StorageObject, error) {
	objects, err := s.PutStorageObjects(ctx, []StorageWriteRequest{{
		Collection: collection, Owner: owner, Key: key, Revision: revision, Value: value,
	}})
	if err != nil {
		return StorageObject{}, err
	}
	return objects[0], nil
}

func PutObjectTx(ctx context.Context, tx *sql.Tx, input StorageWriteRequest) (StorageObject, error) {
	collection, owner, key := input.Collection.Key, input.Owner, input.Key
	next := rand.Text()
	if input.Revision == "" {
		var objects int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM storage_objects WHERE collection_key = $1 AND owner_id = $2`,
			collection, owner).Scan(&objects); err != nil {
			return StorageObject{}, err
		}
		if objects >= MaxObjectsPerOwner {
			return StorageObject{}, ErrQuota
		}
		var policy StoragePolicy
		if owner == SystemStorageOwner {
			policy = StoragePolicy{Read: StorageReadServer, ServerWriteOnly: true}
		} else if input.Policy != nil {
			policy = *input.Policy
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO storage_objects
			(collection_key, owner_id, object_key, format_version, revision, value_data, read_access, server_write_only)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, collection, owner, key, Format, next, []byte(input.Value),
			policy.Read, policy.ServerWriteOnly); err != nil {
			if postgres.SQLState(err) == "22P05" || postgres.SQLState(err) == "22003" {
				return StorageObject{}, ErrInvalid
			}
			return StorageObject{}, postgres.DuplicateRecord(err)
		}
	} else {
		var readAccess, serverWriteOnly any
		if input.Policy != nil {
			readAccess, serverWriteOnly = input.Policy.Read, input.Policy.ServerWriteOnly
		}
		changed, err := tx.ExecContext(ctx, `UPDATE storage_objects SET value_data = $1, revision = $2,
			read_access = COALESCE($3, read_access), server_write_only = COALESCE($4, server_write_only)
			WHERE collection_key = $5 AND owner_id = $6 AND object_key = $7 AND revision = $8 AND format_version = $9`,
			[]byte(input.Value), next, readAccess, serverWriteOnly, collection, owner, key, input.Revision, Format)
		if postgres.SQLState(err) == "22P05" || postgres.SQLState(err) == "22003" {
			return StorageObject{}, ErrInvalid
		}
		if err := postgres.ChangedRevision(changed, err); err != nil {
			return StorageObject{}, err
		}
	}
	if err := refreshStorageIndexValues(ctx, tx, collection, owner, key); err != nil {
		return StorageObject{}, err
	}
	return ScanObject(tx.QueryRowContext(ctx, `SELECT `+objectColumns+` FROM storage_objects
		WHERE collection_key = $1 AND owner_id = $2 AND object_key = $3`, collection, owner, key))
}

func ValidateWrite(input StorageWriteRequest) error {
	if !ValidWrite(input) {
		return ErrInvalid
	}
	if input.Collection.Validate != nil {
		return input.Collection.Validate(input.Value)
	}
	return nil
}

func ValidWrite(input StorageWriteRequest) bool {
	return jsondoc.ValidObject(input.Value, maxValueBytes) && (input.Revision == "" || ValidRevision(input.Revision)) &&
		validStoragePolicy(input.Owner, input.Policy)
}

func ValidRevision(value string) bool { return len(value) == 26 && keys.Valid(value, 26) }
