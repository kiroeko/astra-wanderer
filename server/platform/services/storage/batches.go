package storage

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

const MaxBatch = 64

type StorageObjectRef struct {
	Collection string `json:"collection"`
	Owner      string `json:"owner_id,omitempty"`
	Key        string `json:"key"`
}

func (ref StorageObjectRef) Valid() bool {
	return keys.Valid(ref.Collection, 48) && validStorageOwner(ref.Owner) && keys.Valid(ref.Key, 64)
}

func validStorageOwner(owner string) bool {
	return owner == SystemStorageOwner || keys.Valid(owner, 64)
}

type StorageWriteRequest struct {
	Collection StorageCollection
	Owner      string
	Key        string
	Revision   string
	Value      json.RawMessage
	// A nil Policy preserves an existing policy or inherits the collection on create.
	Policy *StoragePolicy
}

func (write StorageWriteRequest) ObjectRef() StorageObjectRef {
	return StorageObjectRef{Collection: write.Collection.Key, Owner: write.Owner, Key: write.Key}
}

type StorageDeleteRequest struct {
	StorageObjectRef
	Revision string `json:"revision"`
}

// ReadStorageObjects fetches a trusted list of references from one database
// snapshot. Each found object occurs once in the order first requested.
// Callers must authorize the references.
func (s Repository) ReadStorageObjects(ctx context.Context, refs []StorageObjectRef) ([]StorageObject, error) {
	return s.ReadVisibleObjects(ctx, refs, "")
}

func (s Repository) ReadVisibleObjects(ctx context.Context, refs []StorageObjectRef, viewer string) ([]StorageObject, error) {
	if len(refs) > MaxBatch {
		return nil, ErrInvalid
	}
	objects := make([]StorageObject, 0, len(refs))
	if len(refs) == 0 {
		return objects, nil
	}
	keys := make([]StorageObjectRef, 0, len(refs))
	found := make(map[StorageObjectRef]StorageObject, len(refs))
	collections, owners, objectsKeys := make([]string, 0, len(refs)), make([]string, 0, len(refs)), make([]string, 0, len(refs))
	for _, ref := range refs {
		if !ref.Valid() {
			return nil, ErrInvalid
		}
		if _, seen := found[ref]; seen {
			continue
		}
		found[ref] = StorageObject{}
		keys = append(keys, ref)
		collections = append(collections, ref.Collection)
		owners = append(owners, ref.Owner)
		objectsKeys = append(objectsKeys, ref.Key)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+objectColumns+` FROM storage_objects o
		WHERE (collection_key, owner_id, object_key) IN (SELECT * FROM unnest($2::text[], $3::text[], $4::text[]))
		AND `+storageVisible, viewer, collections, owners, objectsKeys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		object, err := ScanObject(rows)
		if err != nil {
			return nil, err
		}
		found[StorageObjectRef{Collection: object.Collection, Owner: object.Owner, Key: object.Key}] = object
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, ref := range keys {
		if object := found[ref]; object.Revision != "" {
			objects = append(objects, object)
		}
	}
	return objects, nil
}

// PutStorageObjects creates or conditionally updates a batch in one transaction.
// Results follow input order. Every successful write receives a new revision.
// This method uses trusted collections and owners supplied by the caller.
func (s Repository) PutStorageObjects(ctx context.Context, inputs []StorageWriteRequest) ([]StorageObject, error) {
	return s.putStorageObjects(ctx, inputs, false)
}

func (s Repository) putStorageObjects(ctx context.Context, inputs []StorageWriteRequest, playerWrite bool) ([]StorageObject, error) {
	if len(inputs) > MaxBatch {
		return nil, ErrInvalid
	}
	objects := make([]StorageObject, len(inputs))
	if len(inputs) == 0 {
		return objects, nil
	}
	targets := make([]BatchTarget, len(inputs))
	var createOwners []string
	for i, input := range inputs {
		targets[i] = BatchTarget{input.ObjectRef(), i}
		if input.Revision == "" && input.Owner != SystemStorageOwner {
			createOwners = append(createOwners, input.Owner)
		}
	}
	if err := SortTargets(targets); err != nil {
		return nil, err
	}
	for _, input := range inputs {
		if playerWrite && input.Policy != nil {
			return nil, ErrForbidden
		}
		if err := ValidateWrite(input); err != nil {
			return nil, err
		}
	}
	slices.Sort(createOwners)
	createOwners = slices.Compact(createOwners)
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) ([]StorageObject, error) {
		if err := lockBatchScopes(ctx, tx, targets); err != nil {
			return nil, err
		}
		// Serialize creates with other writers enforcing the per-owner quota.
		if err := lockAccounts(ctx, tx, createOwners...); err != nil {
			return nil, err
		}
		for _, target := range targets {
			input := inputs[target.InputIndex]
			if playerWrite && input.Revision != "" {
				if err := requireStorageOwnerWrite(ctx, tx, target.Ref); err != nil {
					return nil, err
				}
			}
			object, err := putObject(ctx, tx, input)
			if err != nil {
				return nil, err
			}
			objects[target.InputIndex] = object
		}
		return objects, nil
	})
}

// DeleteStorageObjects conditionally deletes every object or leaves them all
// unchanged. As with writes, callers must authorize collection and ownership.
func (s Repository) DeleteStorageObjects(ctx context.Context, inputs []StorageDeleteRequest) error {
	return s.deleteStorageObjects(ctx, inputs, false)
}

func (s Repository) deleteStorageObjects(ctx context.Context, inputs []StorageDeleteRequest, playerWrite bool) error {
	if len(inputs) > MaxBatch {
		return ErrInvalid
	}
	if len(inputs) == 0 {
		return nil
	}
	targets := make([]BatchTarget, len(inputs))
	for i, input := range inputs {
		if !ValidRevision(input.Revision) {
			return ErrInvalid
		}
		targets[i] = BatchTarget{input.StorageObjectRef, i}
	}
	if err := SortTargets(targets); err != nil {
		return err
	}
	_, err := postgres.InTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		if err := lockBatchScopes(ctx, tx, targets); err != nil {
			return struct{}{}, err
		}
		for _, target := range targets {
			if playerWrite {
				if err := requireStorageOwnerWrite(ctx, tx, target.Ref); err != nil {
					return struct{}{}, err
				}
			}
			if err := deleteObject(ctx, tx, inputs[target.InputIndex]); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, nil
	})
	return err
}

func deleteObject(ctx context.Context, tx *sql.Tx, input StorageDeleteRequest) error {
	result, err := tx.ExecContext(ctx, `DELETE FROM storage_objects
		WHERE collection_key = $1 AND owner_id = $2 AND object_key = $3 AND revision = $4`,
		input.Collection, input.Owner, input.Key, input.Revision)
	return postgres.ChangedRevision(result, err)
}

type BatchTarget struct {
	Ref        StorageObjectRef
	InputIndex int
}

func SortTargets(targets []BatchTarget) error {
	// Use primary-key order for both writes and deletes, regardless of request order.
	slices.SortFunc(targets, func(a, b BatchTarget) int {
		return cmp.Or(cmp.Compare(a.Ref.Collection, b.Ref.Collection), cmp.Compare(a.Ref.Owner, b.Ref.Owner),
			cmp.Compare(a.Ref.Key, b.Ref.Key))
	})
	for i, target := range targets {
		if !target.Ref.Valid() || i > 0 && targets[i-1].Ref == target.Ref {
			return ErrInvalid
		}
	}
	return nil
}

type BatchWriter struct {
	tx      *sql.Tx
	targets map[StorageObjectRef]struct{}
}

// LockBatchTx reserves the collection scopes for the declared targets. Call
// it before any account or object locks. A composed batch that creates for
// multiple owners takes their account locks in ID order before the first Put.
func LockBatchTx(ctx context.Context, tx *sql.Tx, targets []BatchTarget) (BatchWriter, error) {
	if tx == nil {
		return BatchWriter{}, ErrInvalid
	}
	ordered := slices.Clone(targets)
	if err := SortTargets(ordered); err != nil {
		return BatchWriter{}, err
	}
	if err := lockBatchScopes(ctx, tx, ordered); err != nil {
		return BatchWriter{}, err
	}
	writer := BatchWriter{tx: tx, targets: make(map[StorageObjectRef]struct{}, len(ordered))}
	for _, target := range ordered {
		writer.targets[target.Ref] = struct{}{}
	}
	return writer, nil
}

// PreparedWrite contains a snapshot validated before taking database locks.
type PreparedWrite struct{ input StorageWriteRequest }

func PrepareWrite(input StorageWriteRequest) (PreparedWrite, error) {
	if !input.ObjectRef().Valid() {
		return PreparedWrite{}, ErrInvalid
	}
	input.Value = slices.Clone(input.Value)
	if input.Policy != nil {
		policy := *input.Policy
		input.Policy = &policy
	}
	if err := ValidateWrite(input); err != nil {
		return PreparedWrite{}, err
	}
	return PreparedWrite{input}, nil
}

// Put updates a previously validated object and its index.
func (w BatchWriter) Put(ctx context.Context, write PreparedWrite) (StorageObject, error) {
	input := write.input
	if _, declared := w.targets[input.ObjectRef()]; !declared {
		return StorageObject{}, ErrInvalid
	}
	if input.Revision == "" && input.Owner != SystemStorageOwner {
		if err := lockAccounts(ctx, w.tx, input.Owner); err != nil {
			return StorageObject{}, err
		}
	}
	return putObject(ctx, w.tx, input)
}

func (w BatchWriter) Delete(ctx context.Context, input StorageDeleteRequest) error {
	if _, declared := w.targets[input.StorageObjectRef]; !declared || !ValidRevision(input.Revision) {
		return ErrInvalid
	}
	return deleteObject(ctx, w.tx, input)
}

func lockBatchScopes(ctx context.Context, tx *sql.Tx, targets []BatchTarget) error {
	for first := 0; first < len(targets); {
		collection := targets[first].Ref.Collection
		system := targets[first].Ref.Owner == SystemStorageOwner
		next := first + 1
		for ; next < len(targets) && targets[next].Ref.Collection == collection; next++ {
			system = system || targets[next].Ref.Owner == SystemStorageOwner
		}
		// System objects have no account row to serialize quota checks.
		if err := LockScopeTx(ctx, tx, collection, system); err != nil {
			return err
		}
		first = next
	}
	return nil
}

type StorageBatch[T any] struct {
	Objects []T `json:"objects"`
}

// PutPlayerObjects enforces the current object policy in the write transaction.
func (s Repository) PutPlayerObjects(ctx context.Context, inputs []StorageWriteRequest) ([]StorageObject, error) {
	return s.putStorageObjects(ctx, inputs, true)
}

// DeletePlayerObjects enforces the current object policy in the delete transaction.
func (s Repository) DeletePlayerObjects(ctx context.Context, inputs []StorageDeleteRequest) error {
	return s.deleteStorageObjects(ctx, inputs, true)
}
