package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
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

type storageWrite struct {
	Revision string          `json:"revision"`
	Value    json.RawMessage `json:"value"`
}

type StoragePage struct {
	Objects []StorageObject `json:"objects"`
	NextKey string          `json:"next_key,omitempty"`
}

const storageFormat = 1
const maxObjectsPerOwner = 64

// SystemStorageOwner is the reserved owner for server-owned collection objects.
// Player HTTP routes accept account IDs only.
const SystemStorageOwner = "@system"

const objectColumns = `collection_key, owner_id, object_key, format_version, revision, value_data, read_access, server_write_only`

func scanObject(row rowScanner) (StorageObject, error) {
	return scanObjectWithColumns(row)
}

func scanObjectWithColumns(row rowScanner, extra ...any) (StorageObject, error) {
	var object StorageObject
	var value []byte
	columns := append([]any{&object.Collection, &object.Owner, &object.Key, &object.FormatVersion, &object.Revision, &value,
		&object.Policy.Read, &object.Policy.ServerWriteOnly}, extra...)
	err := row.Scan(columns...)
	if IsMissing(err) {
		return StorageObject{}, ErrNotFound
	}
	if err == nil && object.FormatVersion != storageFormat {
		return StorageObject{}, errors.New("unsupported storage object format")
	}
	object.Value = value
	return object, err
}

func (s *Store) storageObject(ctx context.Context, collection, owner, key, viewer string) (StorageObject, error) {
	return scanObject(s.db.QueryRowContext(ctx, `SELECT `+objectColumns+` FROM storage_objects o
		WHERE collection_key = $2 AND owner_id = $3 AND object_key = $4 AND `+storageVisible, viewer, collection, owner, key))
}

func (s *Store) storageList(ctx context.Context, collection, owner, after, viewer string, limit int) (StoragePage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+objectColumns+` FROM storage_objects o
		WHERE collection_key = $2 AND owner_id = $3 AND object_key > $4 AND `+storageVisible+` ORDER BY object_key LIMIT $5`,
		viewer, collection, owner, after, limit+1)
	if err != nil {
		return StoragePage{}, err
	}
	defer rows.Close()
	page := StoragePage{Objects: make([]StorageObject, 0, limit)}
	for rows.Next() {
		object, err := scanObject(rows)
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
func (s *Store) PutStorageObject(ctx context.Context, collection StorageCollection, owner, key, revision string,
	value json.RawMessage) (StorageObject, error) {
	objects, err := s.PutStorageObjects(ctx, []StorageWriteRequest{{
		Collection: collection, Owner: owner, Key: key, Revision: revision, Value: value,
	}})
	if err != nil {
		return StorageObject{}, err
	}
	return objects[0], nil
}

func putStorageObject(ctx context.Context, tx *sql.Tx, input StorageWriteRequest) (StorageObject, error) {
	collection, owner, key := input.Collection.Key, input.Owner, input.Key
	next := rand.Text()
	if input.Revision == "" {
		var objects int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM storage_objects WHERE collection_key = $1 AND owner_id = $2`,
			collection, owner).Scan(&objects); err != nil {
			return StorageObject{}, err
		}
		if objects >= maxObjectsPerOwner {
			return StorageObject{}, errRateLimited
		}
		var policy StoragePolicy
		if owner == SystemStorageOwner {
			policy = StoragePolicy{Read: StorageReadServer, ServerWriteOnly: true}
		} else if input.Policy != nil {
			policy = *input.Policy
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO storage_objects
			(collection_key, owner_id, object_key, format_version, revision, value_data, read_access, server_write_only)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, collection, owner, key, storageFormat, next, []byte(input.Value),
			policy.Read, policy.ServerWriteOnly); err != nil {
			if SQLState(err) == "22P05" || SQLState(err) == "22003" {
				return StorageObject{}, ErrInvalid
			}
			return StorageObject{}, DuplicateRecord(err)
		}
	} else {
		var readAccess, serverWriteOnly any
		if input.Policy != nil {
			readAccess, serverWriteOnly = input.Policy.Read, input.Policy.ServerWriteOnly
		}
		changed, err := tx.ExecContext(ctx, `UPDATE storage_objects SET value_data = $1, revision = $2,
			read_access = COALESCE($3, read_access), server_write_only = COALESCE($4, server_write_only)
			WHERE collection_key = $5 AND owner_id = $6 AND object_key = $7 AND revision = $8 AND format_version = $9`,
			[]byte(input.Value), next, readAccess, serverWriteOnly, collection, owner, key, input.Revision, storageFormat)
		if SQLState(err) == "22P05" || SQLState(err) == "22003" {
			return StorageObject{}, ErrInvalid
		}
		if err := ChangedSave(changed, err); err != nil {
			return StorageObject{}, err
		}
	}
	if err := refreshStorageIndexValues(ctx, tx, collection, owner, key); err != nil {
		return StorageObject{}, err
	}
	return scanObject(tx.QueryRowContext(ctx, `SELECT `+objectColumns+` FROM storage_objects
		WHERE collection_key = $1 AND owner_id = $2 AND object_key = $3`, collection, owner, key))
}

func validateStorageWrite(input StorageWriteRequest) error {
	if !validStorageWrite(input) {
		return ErrInvalid
	}
	if input.Collection.Validate != nil {
		return input.Collection.Validate(input.Value)
	}
	return nil
}

func validStorageWrite(input StorageWriteRequest) bool {
	return validSave(input.Value) && (input.Revision == "" || validObjectRevision(input.Revision)) &&
		validStoragePolicy(input.Owner, input.Policy)
}

func (a *API) registerStorageRoutes() {
	a.Protect("POST /v1/storage/{collection}/query", a.queryStorage)
	a.Protect("POST /v1/storage/batch/read", a.readStorageBatch)
	a.Protect("POST /v1/storage/batch/write", a.writeStorageBatch)
	a.Protect("POST /v1/storage/batch/delete", a.deleteStorageBatch)
	a.Protect("GET /v1/storage/{collection}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		collection, owner, err := a.storageScope(r, user)
		if err != nil {
			return err
		}
		query := r.URL.Query()
		after := query.Get("after")
		if after != "" && !ValidKey(after, 64) {
			return ErrInvalid
		}
		limit := 32
		if count := query.Get("limit"); count != "" {
			limit, err = strconv.Atoi(count)
			if err != nil || limit < 1 || limit > 64 {
				return ErrInvalid
			}
		}
		scope := StorageScopeHookInput{Collection: collection.Key, Owner: owner}
		input := StorageListHookInput{StorageScopeHookInput: scope, PageHookInput: PageHookInput{Cursor: after, Limit: limit}}
		page, err := runGameREST(a, r, user, "storage.list", input,
			func(ctx context.Context, projected StorageListHookInput) (StoragePage, error) {
				if projected.StorageScopeHookInput != scope || projected.Limit < 1 || projected.Limit > 64 ||
					projected.Cursor != "" && !ValidKey(projected.Cursor, 64) {
					return StoragePage{}, ErrInvalid
				}
				return a.store.storageList(ctx, scope.Collection, scope.Owner, projected.Cursor, user.ID, projected.Limit)
			})
		return Respond(w, page, err)
	})
	a.Protect("GET /v1/storage/{collection}/{key}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		collection, owner, err := a.storageScope(r, user)
		if err != nil {
			return err
		}
		target := StorageObjectRef{Collection: collection.Key, Owner: owner, Key: r.PathValue("key")}
		object, err := runGameREST(a, r, user, "storage.read", target,
			func(ctx context.Context, projected StorageObjectRef) (StorageObject, error) {
				if projected != target {
					return StorageObject{}, ErrInvalid
				}
				return a.store.storageObject(ctx, target.Collection, target.Owner, target.Key, user.ID)
			})
		return Respond(w, object, err)
	})
	a.Protect("PUT /v1/storage/{collection}/{key}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		collection, err := a.writableStorage(r, user)
		if err != nil {
			return err
		}
		var input storageWrite
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		target := StorageObjectRef{Collection: collection.Key, Owner: user.ID, Key: r.PathValue("key")}
		operation := StorageWriteHookInput{StorageObjectRef: target, Revision: input.Revision, Value: input.Value}
		object, err := runGameREST(a, r, user, "storage.write", operation,
			func(ctx context.Context, projected StorageWriteHookInput) (StorageObject, error) {
				if projected.StorageObjectRef != target || projected.Revision != input.Revision {
					return StorageObject{}, ErrInvalid
				}
				objects, err := a.store.putStorageObjects(ctx, []StorageWriteRequest{{
					Collection: collection, Owner: user.ID, Key: target.Key, Revision: input.Revision, Value: projected.Value,
				}}, true)
				if err != nil {
					return StorageObject{}, err
				}
				return objects[0], nil
			})
		return Respond(w, object, err)
	})
	a.Protect("DELETE /v1/storage/{collection}/{key}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		collection, err := a.writableStorage(r, user)
		if err != nil {
			return err
		}
		input := StorageDeleteRequest{
			StorageObjectRef: StorageObjectRef{Collection: collection.Key, Owner: user.ID, Key: r.PathValue("key")},
			Revision:         r.URL.Query().Get("revision"),
		}
		err = runGameRESTEmpty(a, r, user, "storage.delete", input, func(ctx context.Context, projected StorageDeleteRequest) error {
			if projected != input {
				return ErrInvalid
			}
			return a.store.deleteStorageObjects(ctx, []StorageDeleteRequest{input}, true)
		})
		return emptyResponse(w, err)
	})
}

func validObjectRevision(value string) bool { return len(value) == 26 && ValidKey(value, 26) }

func (a *API) storageScope(r *http.Request, user Identity) (StorageCollection, string, error) {
	return a.storageAccess(user, StorageObjectRef{
		Collection: r.PathValue("collection"), Owner: r.URL.Query().Get("owner_id"), Key: r.PathValue("key"),
	}, r.Method == http.MethodPost)
}

func (a *API) storageAccess(user Identity, ref StorageObjectRef, allowWildcard bool) (StorageCollection, string, error) {
	collection, ok := a.collections[ref.Collection]
	if !ok {
		return StorageCollection{}, "", ErrNotFound
	}
	if ref.Key != "" && !ValidKey(ref.Key, 64) {
		return StorageCollection{}, "", ErrInvalid
	}
	owner := ref.Owner
	if owner == "" {
		owner = user.ID
	}
	if owner == "*" && allowWildcard && collection.PublicRead {
		return collection, owner, nil
	}
	if owner == "*" && allowWildcard {
		return StorageCollection{}, "", ErrForbidden
	}
	if !ValidKey(owner, 64) {
		return StorageCollection{}, "", ErrInvalid
	}
	if owner != user.ID && !collection.PublicRead {
		return StorageCollection{}, "", ErrForbidden
	}
	return collection, owner, nil
}

func (a *API) writableStorage(r *http.Request, user Identity) (StorageCollection, error) {
	return a.writableStorageRef(user, StorageObjectRef{
		Collection: r.PathValue("collection"), Owner: r.URL.Query().Get("owner_id"), Key: r.PathValue("key"),
	})
}

func (a *API) writableStorageRef(user Identity, ref StorageObjectRef) (StorageCollection, error) {
	collection, owner, err := a.storageAccess(user, ref, false)
	if err == nil && (owner != user.ID || !collection.ClientWritable) {
		err = ErrForbidden
	}
	return collection, err
}
