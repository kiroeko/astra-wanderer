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
}

type storageWrite struct {
	Revision string          `json:"revision"`
	Value    json.RawMessage `json:"value"`
}

type storagePage struct {
	Objects []StorageObject `json:"objects"`
	NextKey string          `json:"next_key,omitempty"`
}

const storageFormat = 1
const maxObjectsPerOwner = 64
const objectColumns = `collection_key, owner_id, object_key, format_version, revision, value_data`

func scanObject(row rowScanner) (StorageObject, error) {
	var object StorageObject
	var value []byte
	err := row.Scan(&object.Collection, &object.Owner, &object.Key, &object.FormatVersion, &object.Revision, &value)
	if isMissing(err) {
		return StorageObject{}, ErrNotFound
	}
	if err == nil && object.FormatVersion != storageFormat {
		return StorageObject{}, errors.New("unsupported storage object format")
	}
	object.Value = value
	return object, err
}

func (s *Store) storageObject(ctx context.Context, collection, owner, key string) (StorageObject, error) {
	return scanObject(s.db.QueryRowContext(ctx, `SELECT `+objectColumns+` FROM storage_objects
		WHERE collection_key = ? AND owner_id = ? AND object_key = ?`, collection, owner, key))
}

func (s *Store) storageList(ctx context.Context, collection, owner, after string, limit int) (storagePage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+objectColumns+` FROM storage_objects
		WHERE collection_key = ? AND owner_id = ? AND object_key > ? ORDER BY object_key LIMIT ?`, collection, owner, after, limit+1)
	if err != nil {
		return storagePage{}, err
	}
	defer rows.Close()
	page := storagePage{Objects: make([]StorageObject, 0, limit)}
	for rows.Next() {
		object, err := scanObject(rows)
		if err != nil {
			return storagePage{}, err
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
	if !validKey(collection.Key, 48) || !validKey(owner, 64) || !validKey(key, 64) || !validSave(value) ||
		revision != "" && !validObjectRevision(revision) {
		return StorageObject{}, ErrInvalid
	}
	if collection.Validate != nil {
		if err := collection.Validate(value); err != nil {
			return StorageObject{}, err
		}
	}
	return withTx(ctx, s, func(tx *sql.Tx) (StorageObject, error) {
		if err := lockStorageScope(ctx, tx, collection.Key, false); err != nil {
			return StorageObject{}, err
		}
		next := rand.Text()
		if revision == "" {
			if err := lockAccounts(ctx, tx, owner); err != nil {
				return StorageObject{}, err
			}
			var objects int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM storage_objects WHERE collection_key = ? AND owner_id = ?`,
				collection.Key, owner).Scan(&objects); err != nil {
				return StorageObject{}, err
			}
			if objects >= maxObjectsPerOwner {
				return StorageObject{}, errRateLimited
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO storage_objects (collection_key, owner_id, object_key, format_version, revision, value_data)
				VALUES (?, ?, ?, ?, ?, ?)`, collection.Key, owner, key, storageFormat, next, []byte(value)); err != nil {
				return StorageObject{}, duplicateRecord(err)
			}
		} else {
			changed, err := tx.ExecContext(ctx, `UPDATE storage_objects SET value_data = ?, revision = ?
				WHERE collection_key = ? AND owner_id = ? AND object_key = ? AND revision = ? AND format_version = ?`,
				[]byte(value), next, collection.Key, owner, key, revision, storageFormat)
			if err := changedSave(changed, err); err != nil {
				return StorageObject{}, err
			}
		}
		if err := refreshStorageIndexValues(ctx, tx, collection.Key, owner, key); err != nil {
			return StorageObject{}, err
		}
		return scanObject(tx.QueryRowContext(ctx, `SELECT `+objectColumns+` FROM storage_objects
			WHERE collection_key = ? AND owner_id = ? AND object_key = ?`, collection.Key, owner, key))
	})
}

func (a *API) registerStorageRoutes() {
	a.protect("POST /v1/storage/{collection}/query", a.queryStorage)
	a.protect("GET /v1/storage/{collection}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		collection, owner, err := a.storageScope(r, user)
		if err != nil {
			return err
		}
		query := r.URL.Query()
		after := query.Get("after")
		if after != "" && !validKey(after, 64) {
			return ErrInvalid
		}
		limit := 32
		if count := query.Get("limit"); count != "" {
			limit, err = strconv.Atoi(count)
			if err != nil || limit < 1 || limit > 64 {
				return ErrInvalid
			}
		}
		page, err := a.store.storageList(r.Context(), collection.Key, owner, after, limit)
		return respond(w, page, err)
	})
	a.protect("GET /v1/storage/{collection}/{key}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		collection, owner, err := a.storageScope(r, user)
		if err != nil {
			return err
		}
		object, err := a.store.storageObject(r.Context(), collection.Key, owner, r.PathValue("key"))
		return respond(w, object, err)
	})
	a.protect("PUT /v1/storage/{collection}/{key}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		collection, err := a.writableStorage(r, user)
		if err != nil {
			return err
		}
		var input storageWrite
		if err := readJSON(w, r, &input); err != nil {
			return err
		}
		object, err := a.store.PutStorageObject(r.Context(), collection, user.ID, r.PathValue("key"), input.Revision, input.Value)
		return respond(w, object, err)
	})
	a.protect("DELETE /v1/storage/{collection}/{key}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		collection, err := a.writableStorage(r, user)
		if err != nil {
			return err
		}
		revision := r.URL.Query().Get("revision")
		if !validObjectRevision(revision) {
			return ErrInvalid
		}
		_, err = withTx(r.Context(), a.store, func(tx *sql.Tx) (struct{}, error) {
			if err := lockStorageScope(r.Context(), tx, collection.Key, false); err != nil {
				return struct{}{}, err
			}
			result, err := tx.ExecContext(r.Context(), `DELETE FROM storage_objects
				WHERE collection_key = ? AND owner_id = ? AND object_key = ? AND revision = ?`, collection.Key, user.ID,
				r.PathValue("key"), revision)
			return struct{}{}, changedSave(result, err)
		})
		return emptyResponse(w, err)
	})
}

func validObjectRevision(value string) bool { return len(value) == 26 && validKey(value, 26) }

func (a *API) storageScope(r *http.Request, user Identity) (StorageCollection, string, error) {
	collection, ok := a.collections[r.PathValue("collection")]
	if !ok {
		return StorageCollection{}, "", ErrNotFound
	}
	if key := r.PathValue("key"); key != "" && !validKey(key, 64) {
		return StorageCollection{}, "", ErrInvalid
	}
	owner := r.URL.Query().Get("owner_id")
	if owner == "" {
		owner = user.ID
	}
	if owner == "*" && r.Method == http.MethodPost && collection.PublicRead {
		return collection, owner, nil
	}
	if owner == "*" && r.Method == http.MethodPost {
		return StorageCollection{}, "", ErrForbidden
	}
	if !validKey(owner, 64) {
		return StorageCollection{}, "", ErrInvalid
	}
	if owner != user.ID && !collection.PublicRead {
		return StorageCollection{}, "", ErrForbidden
	}
	return collection, owner, nil
}

func (a *API) writableStorage(r *http.Request, user Identity) (StorageCollection, error) {
	collection, owner, err := a.storageScope(r, user)
	if err == nil && (owner != user.ID || !collection.ClientWritable) {
		err = ErrForbidden
	}
	return collection, err
}
