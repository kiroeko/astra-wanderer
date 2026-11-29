package backend

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/services/storage"
)

type operatorStorageRecord struct {
	StorageObjectRef
	FormatVersion uint32                `json:"format_version"`
	Revision      string                `json:"revision"`
	Value         json.RawMessage       `json:"value,omitempty"`
	Policy        operatorStoragePolicy `json:"policy"`
}

func storageRecord(object StorageObject) operatorStorageRecord {
	return operatorStorageRecord{
		StorageObjectRef: StorageObjectRef{Collection: object.Collection, Owner: object.Owner, Key: object.Key},
		FormatVersion:    object.FormatVersion,
		Revision:         object.Revision,
		Value:            object.Value,
		Policy:           operatorStoragePolicy{Read: object.Policy.Read, ServerWriteOnly: object.Policy.ServerWriteOnly},
	}
}

type operatorStorageCollection struct {
	Key            string         `json:"key"`
	PublicRead     bool           `json:"public_read"`
	ClientWritable bool           `json:"client_writable"`
	CanCreate      bool           `json:"can_create"`
	CanUpdate      bool           `json:"can_update"`
	CanDelete      bool           `json:"can_delete"`
	Indexes        []StorageIndex `json:"indexes"`
}

func (a *API) readableStorageCollections(rights operatorStorageRights) []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(a.collections)), func(key string) bool { return !rights.canRead(key) })
}

func (a *API) operatorStorageCollections(ctx context.Context, rights operatorStorageRights) ([]operatorStorageCollection, error) {
	keys := a.readableStorageCollections(rights)
	rows, err := a.store.db.QueryContext(ctx, `SELECT collection_key, index_name, json_path, value_kind, object_filter
		FROM storage_index_definitions WHERE collection_key = ANY($1) ORDER BY collection_key, index_name`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	indexes := make(map[string][]StorageIndex)
	for rows.Next() {
		var collection, path string
		var filter []byte
		var index StorageIndex
		if err := rows.Scan(&collection, &index.Name, &path, &index.Kind, &filter); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(filter, &index.Filter); err != nil {
			return nil, err
		}
		// Registration stores validated dot paths as PostgreSQL JSONPath.
		index.Path = strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(path, `$."`), `"`), `"."`, ".")
		indexes[collection] = append(indexes[collection], index)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	result := make([]operatorStorageCollection, 0, len(keys))
	for _, key := range keys {
		collection := a.collections[key]
		registered := indexes[key]
		if registered == nil {
			registered = []StorageIndex{}
		}
		result = append(result, operatorStorageCollection{
			Key: key, PublicRead: collection.PublicRead, ClientWritable: collection.ClientWritable,
			CanCreate: rights.canCreate(), CanUpdate: rights.canUpdate(key), CanDelete: rights.canDelete(), Indexes: registered,
		})
	}
	return result, nil
}

type operatorStoragePage struct {
	Objects []operatorStorageRecord `json:"objects"`
	Next    string                  `json:"next,omitempty"`
}

func operatorStorageCursor(filter, last StorageObjectRef) string {
	parts := []string{filter.Collection, filter.Owner, filter.Key, last.Collection, last.Owner, last.Key}
	return base64.RawURLEncoding.EncodeToString([]byte(strings.Join(parts, ":")))
}

func parseOperatorStorageCursor(filter StorageObjectRef, cursor string) (StorageObjectRef, error) {
	const maxCursorBytes = 2*(48+64+64) + 5
	if len(cursor) > base64.RawURLEncoding.EncodedLen(maxCursorBytes) {
		return StorageObjectRef{}, ErrInvalid
	}
	value, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil {
		return StorageObjectRef{}, ErrInvalid
	}
	parts := strings.Split(string(value), ":")
	if len(parts) != 6 || parts[0] != filter.Collection || parts[1] != filter.Owner || parts[2] != filter.Key {
		return StorageObjectRef{}, ErrInvalid
	}
	last := StorageObjectRef{Collection: parts[3], Owner: parts[4], Key: parts[5]}
	if !last.Valid() ||
		filter.Collection != "" && filter.Collection != last.Collection ||
		filter.Owner != "" && filter.Owner != last.Owner ||
		filter.Key != "" && filter.Key != last.Key {
		return StorageObjectRef{}, ErrInvalid
	}
	return last, nil
}

func (a *API) listOperatorStorage(ctx context.Context, rights operatorStorageRights, filter, last StorageObjectRef, limit int) (operatorStoragePage, error) {
	where := "collection_key = ANY($1)"
	args := []any{a.readableStorageCollections(rights)}
	bind := func(value any) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args))
	}
	if filter.Collection != "" {
		where += " AND collection_key = " + bind(filter.Collection)
	}
	if filter.Owner != "" {
		where += " AND owner_id = " + bind(filter.Owner)
	}
	if !rights.canReadSystem() {
		where += " AND owner_id <> " + bind(SystemStorageOwner)
	}
	if filter.Key != "" {
		where += " AND object_key = " + bind(filter.Key)
	}
	if last.Collection != "" {
		where += " AND (collection_key, owner_id, object_key) > (" + bind(last.Collection) + ", " + bind(last.Owner) + ", " + bind(last.Key) + ")"
	}
	bound := bind(limit + 1)
	// The list only needs identity, revision and policy. Read values on demand.
	rows, err := a.store.db.QueryContext(ctx, `SELECT collection_key, owner_id, object_key, format_version, revision,
		NULL, read_access, server_write_only FROM storage_objects WHERE `+where+
		" ORDER BY collection_key, owner_id, object_key LIMIT "+bound, args...)
	if err != nil {
		return operatorStoragePage{}, err
	}
	defer rows.Close()
	page := operatorStoragePage{Objects: make([]operatorStorageRecord, 0, limit)}
	for rows.Next() {
		if len(page.Objects) == limit {
			page.Next = operatorStorageCursor(filter, page.Objects[limit-1].StorageObjectRef)
			break
		}
		object, err := storage.ScanObject(rows)
		if err != nil {
			return operatorStoragePage{}, err
		}
		page.Objects = append(page.Objects, storageRecord(object))
	}
	return page, rows.Err()
}

func operatorStorageParameters(r *http.Request, keys ...string) (url.Values, error) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, ErrInvalid
	}
	for key, entries := range values {
		if len(entries) != 1 || !slices.Contains(keys, key) {
			return nil, ErrInvalid
		}
	}
	return values, nil
}

func (a *API) registerOperatorStorageReads() {
	read := func(pattern string, handle func(http.ResponseWriter, *http.Request, operatorStorageRights) error) {
		a.operatorSession(pattern, func(w http.ResponseWriter, r *http.Request, actor Identity) error {
			rights, err := operatorStorageAccess(r.Context(), a.store.db, actor)
			if err != nil {
				return err
			}
			if !rights.canOpen() {
				return ErrForbidden
			}
			return handle(w, r, rights)
		})
	}
	read("GET /v1/admin/storage/collections", func(w http.ResponseWriter, r *http.Request, rights operatorStorageRights) error {
		collections, err := a.operatorStorageCollections(r.Context(), rights)
		return Respond(w, struct {
			Collections []operatorStorageCollection `json:"collections"`
		}{collections}, err)
	})
	read("GET /v1/admin/storage/objects", a.operatorStorageList)
	read("GET /v1/admin/storage/objects/{collection}/{owner}/{key}", a.operatorStorageDetail)
	a.operatorSession("POST /v1/admin/storage/{collection}/query", a.operatorStorageQuery)
	a.registerOperatorStorageGrants()
}

func (a *API) operatorStorageList(w http.ResponseWriter, r *http.Request, rights operatorStorageRights) error {
	values, err := operatorStorageParameters(r, "collection", "owner_id", "key", "after", "limit")
	if err != nil {
		return err
	}
	filter := StorageObjectRef{Collection: values.Get("collection"), Owner: values.Get("owner_id"), Key: values.Get("key")}
	if filter.Collection != "" && !ValidKey(filter.Collection, 48) ||
		filter.Owner != "" && filter.Owner != SystemStorageOwner && !ValidKey(filter.Owner, 64) ||
		filter.Key != "" && !ValidKey(filter.Key, 64) {
		return ErrInvalid
	}
	if filter.Collection != "" && !rights.canRead(filter.Collection) || filter.Owner == SystemStorageOwner && !rights.canReadSystem() {
		return ErrForbidden
	}
	if _, found := a.collections[filter.Collection]; filter.Collection != "" && !found {
		return ErrNotFound
	}
	limit := 32
	if count := values.Get("limit"); count != "" {
		limit, err = strconv.Atoi(count)
		if err != nil || limit < 1 || limit > 64 {
			return ErrInvalid
		}
	}
	var last StorageObjectRef
	if cursor := values.Get("after"); cursor != "" {
		last, err = parseOperatorStorageCursor(filter, cursor)
		if err != nil {
			return err
		}
		if _, found := a.collections[last.Collection]; !found {
			return ErrInvalid
		}
		if !rights.canReadOwner(last.Collection, last.Owner) {
			return ErrForbidden
		}
	}
	page, err := a.listOperatorStorage(r.Context(), rights, filter, last, limit)
	return Respond(w, page, err)
}

func (a *API) operatorStorageDetail(w http.ResponseWriter, r *http.Request, rights operatorStorageRights) error {
	if !rights.canReadOwner(r.PathValue("collection"), r.PathValue("owner")) {
		return ErrForbidden
	}
	ref, _, err := a.operatorStorageTarget(r)
	if err != nil {
		return err
	}
	object, err := a.store.ReadObject(r.Context(), ref.Collection, ref.Owner, ref.Key, "")
	return Respond(w, struct {
		operatorStorageRecord
		ValueJSON string `json:"value_json"`
	}{storageRecord(object), string(object.Value)}, err)
}

func (a *API) operatorStorageQuery(w http.ResponseWriter, r *http.Request, actor Identity) error {
	ctx, cancel := context.WithTimeout(r.Context(), storageIndexQueryTimeout)
	defer cancel()
	tx, err := a.store.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rights, err := operatorStorageAccess(ctx, tx, actor)
	if err != nil {
		return err
	}
	if !rights.canOpen() {
		return ErrForbidden
	}
	collection := r.PathValue("collection")
	if !ValidKey(collection, 48) {
		return ErrInvalid
	}
	if !rights.canRead(collection) {
		return ErrForbidden
	}
	if _, found := a.collections[collection]; !found {
		return ErrNotFound
	}
	params, err := operatorStorageParameters(r, "owner_id")
	if err != nil {
		return err
	}
	owner := params.Get("owner_id")
	if owner == "" {
		owner = "*"
	} else if owner != SystemStorageOwner && !ValidKey(owner, 64) {
		return ErrInvalid
	}
	if !rights.canReadOwner(collection, owner) {
		return ErrForbidden
	}
	var query storageQuery
	if err := ReadJSON(w, r, &query); err != nil {
		return err
	}
	indexes, err := queryOperatorStorageIndexes(ctx, tx, collection)
	if err != nil {
		return err
	}
	scope := storageIndexScope{Collection: collection, Owner: owner, Actor: actor.ID,
		Operator: true, IncludeSystem: rights.canReadSystem(), Scoped: !rights.has("storage.read")}
	page, err := storage.QueryIndexPage(ctx, tx, scope, indexes, query, ErrNotFound)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	objects := make([]operatorStorageRecord, 0, len(page.Objects))
	for _, object := range page.Objects {
		objects = append(objects, storageRecord(object))
	}
	return Respond(w, operatorStoragePage{Objects: objects, Next: page.Next}, nil)
}

func queryOperatorStorageIndexes(ctx context.Context, db operatorStorageReader, collection string) ([]StorageIndex, error) {
	rows, err := db.QueryContext(ctx, `SELECT index_name, value_kind FROM storage_index_definitions WHERE collection_key = $1`, collection)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var indexes []StorageIndex
	for rows.Next() {
		var index StorageIndex
		if err := rows.Scan(&index.Name, &index.Kind); err != nil {
			return nil, err
		}
		indexes = append(indexes, index)
	}
	return indexes, rows.Err()
}
