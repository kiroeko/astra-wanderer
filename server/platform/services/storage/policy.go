package storage

import (
	"context"
	"crypto/rand"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

type StorageReadAccess uint8

const (
	StorageReadCollection StorageReadAccess = iota
	StorageReadOwner
	StorageReadServer
)

// StoragePolicy narrows the player permissions of a collection. The zero
// policy inherits the collection. A server-readable-only object cannot be
// mutated through player routes, even if ServerWriteOnly is false.
type StoragePolicy struct {
	Read            StorageReadAccess
	ServerWriteOnly bool
}

func (policy StoragePolicy) valid() bool {
	return policy.Read <= StorageReadServer
}

func validStoragePolicy(owner string, policy *StoragePolicy) bool {
	return policy == nil || policy.valid() && (owner != SystemStorageOwner || policy.Read == StorageReadServer && policy.ServerWriteOnly)
}

// All player reads apply the object policy after authorizing collection access.
// An empty viewer is used only by trusted server code. Keep the SQL values
// aligned with StorageReadCollection and StorageReadOwner.
const storageVisible = "($1::text = '' OR (o.owner_id <> '@system' AND (o.read_access = 0 OR (o.read_access = 1 AND o.owner_id = $1))))"

// SetStorageObjectPolicy changes an object's policy and advances its revision
// without changing its value. Only trusted callers can invoke this API.
func (s Repository) SetStorageObjectPolicy(ctx context.Context, ref StorageObjectRef, revision string, policy StoragePolicy) (StorageObject, error) {
	if !ref.Valid() || !ValidRevision(revision) || !validStoragePolicy(ref.Owner, &policy) {
		return StorageObject{}, ErrInvalid
	}
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) (StorageObject, error) {
		if err := LockScopeTx(ctx, tx, ref.Collection, false); err != nil {
			return StorageObject{}, err
		}
		result, err := tx.ExecContext(ctx, `UPDATE storage_objects SET read_access = $1, server_write_only = $2, revision = $3
			WHERE collection_key = $4 AND owner_id = $5 AND object_key = $6 AND revision = $7 AND format_version = $8`,
			policy.Read, policy.ServerWriteOnly, rand.Text(), ref.Collection, ref.Owner, ref.Key, revision, Format)
		if err := postgres.ChangedRevision(result, err); err != nil {
			return StorageObject{}, err
		}
		if err := refreshStorageIndexValues(ctx, tx, ref.Collection, ref.Owner, ref.Key); err != nil {
			return StorageObject{}, err
		}
		return ScanObject(tx.QueryRowContext(ctx, `SELECT `+objectColumns+` FROM storage_objects
			WHERE collection_key = $1 AND owner_id = $2 AND object_key = $3`, ref.Collection, ref.Owner, ref.Key))
	})
}

// Check the current policy under the same row lock as the following CAS write
// or delete. Missing objects are handled by the normal revision check.
func requireStorageOwnerWrite(ctx context.Context, tx *sql.Tx, ref StorageObjectRef) error {
	var policy StoragePolicy
	err := tx.QueryRowContext(ctx, `SELECT read_access, server_write_only FROM storage_objects
		WHERE collection_key = $1 AND owner_id = $2 AND object_key = $3 FOR UPDATE`,
		ref.Collection, ref.Owner, ref.Key).Scan(&policy.Read, &policy.ServerWriteOnly)
	if postgres.IsMissing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if policy.Read == StorageReadServer || policy.ServerWriteOnly {
		return ErrForbidden
	}
	return nil
}
