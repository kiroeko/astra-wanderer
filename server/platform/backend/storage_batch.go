package backend

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
)

const maxStorageBatch = 64

type StorageObjectRef struct {
	Collection string `json:"collection"`
	Owner      string `json:"owner_id,omitempty"`
	Key        string `json:"key"`
}

func (ref StorageObjectRef) valid() bool {
	return ValidKey(ref.Collection, 48) && validStorageOwner(ref.Owner) && ValidKey(ref.Key, 64)
}

func validStorageOwner(owner string) bool {
	return owner == SystemStorageOwner || ValidKey(owner, 64)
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

func (write StorageWriteRequest) objectRef() StorageObjectRef {
	return StorageObjectRef{Collection: write.Collection.Key, Owner: write.Owner, Key: write.Key}
}

type StorageDeleteRequest struct {
	StorageObjectRef
	Revision string `json:"revision"`
}

// ReadStorageObjects fetches a trusted list of references from one database
// snapshot. Each found object occurs once in the order first requested.
// Callers must authorize the references.
func (s *Store) ReadStorageObjects(ctx context.Context, refs []StorageObjectRef) ([]StorageObject, error) {
	return s.readStorageObjects(ctx, refs, "")
}

func (s *Store) readStorageObjects(ctx context.Context, refs []StorageObjectRef, viewer string) ([]StorageObject, error) {
	if len(refs) > maxStorageBatch {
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
		if !ref.valid() {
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
		object, err := scanObject(rows)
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
func (s *Store) PutStorageObjects(ctx context.Context, inputs []StorageWriteRequest) ([]StorageObject, error) {
	return s.putStorageObjects(ctx, inputs, false)
}

func (s *Store) putStorageObjects(ctx context.Context, inputs []StorageWriteRequest, playerWrite bool) ([]StorageObject, error) {
	if len(inputs) > maxStorageBatch {
		return nil, ErrInvalid
	}
	objects := make([]StorageObject, len(inputs))
	if len(inputs) == 0 {
		return objects, nil
	}
	targets := make([]storageBatchTarget, len(inputs))
	var createOwners []string
	for i, input := range inputs {
		targets[i] = storageBatchTarget{input.objectRef(), i}
		if input.Revision == "" && input.Owner != SystemStorageOwner {
			createOwners = append(createOwners, input.Owner)
		}
	}
	if err := sortStorageTargets(targets); err != nil {
		return nil, err
	}
	for _, input := range inputs {
		if playerWrite && input.Policy != nil {
			return nil, ErrForbidden
		}
		if err := validateStorageWrite(input); err != nil {
			return nil, err
		}
	}
	slices.Sort(createOwners)
	createOwners = slices.Compact(createOwners)
	return InTx(ctx, s, func(tx *sql.Tx) ([]StorageObject, error) {
		if err := lockStorageBatch(ctx, tx, targets); err != nil {
			return nil, err
		}
		// Serialize creates with other writers enforcing the per-owner quota.
		if err := lockAccounts(ctx, tx, createOwners...); err != nil {
			return nil, err
		}
		for _, target := range targets {
			input := inputs[target.inputIndex]
			if playerWrite && input.Revision != "" {
				if err := requireStorageOwnerWrite(ctx, tx, target.ref); err != nil {
					return nil, err
				}
			}
			object, err := putStorageObject(ctx, tx, input)
			if err != nil {
				return nil, err
			}
			objects[target.inputIndex] = object
		}
		return objects, nil
	})
}

// DeleteStorageObjects conditionally deletes every object or leaves them all
// unchanged. As with writes, callers must authorize collection and ownership.
func (s *Store) DeleteStorageObjects(ctx context.Context, inputs []StorageDeleteRequest) error {
	return s.deleteStorageObjects(ctx, inputs, false)
}

func (s *Store) deleteStorageObjects(ctx context.Context, inputs []StorageDeleteRequest, playerWrite bool) error {
	if len(inputs) > maxStorageBatch {
		return ErrInvalid
	}
	if len(inputs) == 0 {
		return nil
	}
	targets := make([]storageBatchTarget, len(inputs))
	for i, input := range inputs {
		if !validObjectRevision(input.Revision) {
			return ErrInvalid
		}
		targets[i] = storageBatchTarget{input.StorageObjectRef, i}
	}
	if err := sortStorageTargets(targets); err != nil {
		return err
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := lockStorageBatch(ctx, tx, targets); err != nil {
			return struct{}{}, err
		}
		for _, target := range targets {
			if playerWrite {
				if err := requireStorageOwnerWrite(ctx, tx, target.ref); err != nil {
					return struct{}{}, err
				}
			}
			if err := deleteStorageObject(ctx, tx, inputs[target.inputIndex]); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, nil
	})
	return err
}

func deleteStorageObject(ctx context.Context, tx *sql.Tx, input StorageDeleteRequest) error {
	result, err := tx.ExecContext(ctx, `DELETE FROM storage_objects
		WHERE collection_key = $1 AND owner_id = $2 AND object_key = $3 AND revision = $4`,
		input.Collection, input.Owner, input.Key, input.Revision)
	return ChangedSave(result, err)
}

type storageBatchTarget struct {
	ref        StorageObjectRef
	inputIndex int
}

func sortStorageTargets(targets []storageBatchTarget) error {
	// Use primary-key order for both writes and deletes, regardless of request order.
	slices.SortFunc(targets, func(a, b storageBatchTarget) int {
		return cmp.Or(cmp.Compare(a.ref.Collection, b.ref.Collection), cmp.Compare(a.ref.Owner, b.ref.Owner),
			cmp.Compare(a.ref.Key, b.ref.Key))
	})
	for i, target := range targets {
		if !target.ref.valid() || i > 0 && targets[i-1].ref == target.ref {
			return ErrInvalid
		}
	}
	return nil
}

func lockStorageBatch(ctx context.Context, tx *sql.Tx, targets []storageBatchTarget) error {
	for first := 0; first < len(targets); {
		collection := targets[first].ref.Collection
		system := targets[first].ref.Owner == SystemStorageOwner
		next := first + 1
		for ; next < len(targets) && targets[next].ref.Collection == collection; next++ {
			system = system || targets[next].ref.Owner == SystemStorageOwner
		}
		// System objects have no account row to serialize quota checks.
		if err := lockStorageScope(ctx, tx, collection, system); err != nil {
			return err
		}
		first = next
	}
	return nil
}

type StorageBatch[T any] struct {
	Objects []T `json:"objects"`
}

func (a *API) readStorageBatch(w http.ResponseWriter, r *http.Request, user Identity) error {
	var input StorageBatch[StorageObjectRef]
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	page, err := runGameREST(a, r, user, "storage.batch_read", input,
		func(ctx context.Context, projected StorageBatch[StorageObjectRef]) (StorageBatch[StorageObject], error) {
			for i, ref := range projected.Objects {
				_, owner, err := a.storageAccess(user, ref, false)
				if err != nil {
					return StorageBatch[StorageObject]{}, err
				}
				projected.Objects[i].Owner = owner
			}
			objects, err := a.store.readStorageObjects(ctx, projected.Objects, user.ID)
			return StorageBatch[StorageObject]{Objects: objects}, err
		})
	return Respond(w, page, err)
}

func (a *API) writeStorageBatch(w http.ResponseWriter, r *http.Request, user Identity) error {
	var input StorageBatch[StorageWriteHookInput]
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	page, err := runGameREST(a, r, user, "storage.batch_write", input,
		func(ctx context.Context, projected StorageBatch[StorageWriteHookInput]) (StorageBatch[StorageObject], error) {
			if !validStorageHookWrites(input.Objects, projected.Objects) {
				return StorageBatch[StorageObject]{}, ErrInvalid
			}
			writes := make([]StorageWriteRequest, 0, len(projected.Objects))
			for _, item := range projected.Objects {
				collection, err := a.writableStorageRef(user, item.StorageObjectRef)
				if err != nil {
					return StorageBatch[StorageObject]{}, err
				}
				writes = append(writes, StorageWriteRequest{Collection: collection, Owner: user.ID, Key: item.Key,
					Revision: item.Revision, Value: item.Value})
			}
			objects, err := a.store.putStorageObjects(ctx, writes, true)
			return StorageBatch[StorageObject]{Objects: objects}, err
		})
	return Respond(w, page, err)
}

func (a *API) deleteStorageBatch(w http.ResponseWriter, r *http.Request, user Identity) error {
	var input StorageBatch[StorageDeleteRequest]
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	err := runGameRESTEmpty(a, r, user, "storage.batch_delete", input,
		func(ctx context.Context, projected StorageBatch[StorageDeleteRequest]) error {
			if !slices.Equal(input.Objects, projected.Objects) {
				return ErrInvalid
			}
			for i, item := range projected.Objects {
				if _, err := a.writableStorageRef(user, item.StorageObjectRef); err != nil {
					return err
				}
				projected.Objects[i].Owner = user.ID
			}
			return a.store.deleteStorageObjects(ctx, projected.Objects, true)
		})
	return emptyResponse(w, err)
}
