package backend

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// A registered scalar JSON field. Path uses dot-separated object keys.
type StorageIndex struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Kind string `json:"kind"`
}

func ValidateStorageIndexes(indexes []StorageIndex) error {
	if len(indexes) > 16 {
		return fmt.Errorf("%w: a collection supports up to 16 indexes", ErrInvalid)
	}
	names := make(map[string]bool)
	for _, index := range indexes {
		if !ValidKey(index.Name, 48) || names[index.Name] || (index.Kind != "string" && index.Kind != "number") {
			return fmt.Errorf("%w: invalid or duplicate storage index %q", ErrInvalid, index.Name)
		}
		parts := strings.Split(index.Path, ".")
		if len(parts) > 8 || len(index.Path) > 120 {
			return fmt.Errorf("%w: invalid storage index path %q", ErrInvalid, index.Path)
		}
		for _, part := range parts {
			if !ValidKey(part, 48) {
				return fmt.Errorf("%w: invalid storage index path %q", ErrInvalid, index.Path)
			}
		}
		names[index.Name] = true
	}
	return nil
}

func (s *Store) registerStorageIndexes(ctx context.Context, collection StorageCollection) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := lockStorageScope(ctx, tx, collection.Key, true); err != nil {
			return struct{}{}, err
		}
		for _, index := range collection.Indexes {
			path := `$."` + strings.ReplaceAll(index.Path, ".", `"."`) + `"`
			var existingPath, kind string
			err := tx.QueryRowContext(ctx, `SELECT json_path, value_kind FROM storage_index_definitions
				WHERE collection_key = ? AND index_name = ?`, collection.Key, index.Name).Scan(&existingPath, &kind)
			if err == nil {
				if existingPath != path || kind != index.Kind {
					return struct{}{}, fmt.Errorf("%w: %s.%s already indexes %s as %s", ErrConflict, collection.Key, index.Name, existingPath, kind)
				}
				continue
			}
			if !IsMissing(err) {
				return struct{}{}, err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO storage_index_definitions
				(collection_key, index_name, json_path, value_kind) VALUES (?, ?, ?, ?)`, collection.Key, index.Name, path, index.Kind); err != nil {
				return struct{}{}, err
			}
			if err := projectStorageIndex(ctx, tx, "d.collection_key = ? AND d.index_name = ?", collection.Key, index.Name); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, nil
	})
	return err
}

// An index registration locks a collection exclusively during its backfill.
// Concurrent writers share this lock and maintain every committed definition,
// including fields registered by another host.
func lockStorageScope(ctx context.Context, tx *sql.Tx, collection string, exclusive bool) error {
	clause := "FOR SHARE"
	if exclusive {
		clause = "FOR UPDATE"
	}
	var key string
	err := tx.QueryRowContext(ctx, "SELECT collection_key FROM storage_index_scopes WHERE collection_key = ? "+clause, collection).Scan(&key)
	if IsMissing(err) {
		_, err = tx.ExecContext(ctx, `INSERT INTO storage_index_scopes (collection_key) VALUES (?)
			ON DUPLICATE KEY UPDATE collection_key = collection_key`, collection)
	}
	return err
}

func refreshStorageIndexValues(ctx context.Context, tx *sql.Tx, collection, owner, key string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM storage_index_values
		WHERE collection_key = ? AND owner_id = ? AND object_key = ?`, collection, owner, key); err != nil {
		return err
	}
	return projectStorageIndex(ctx, tx, "o.collection_key = ? AND o.owner_id = ? AND o.object_key = ?", collection, owner, key)
}

func projectStorageIndex(ctx context.Context, tx *sql.Tx, predicate string, args ...any) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO storage_index_values
		(collection_key, index_name, owner_id, object_key, text_value, number_value)
		SELECT collection_key, index_name, owner_id, object_key,
			IF(value_kind = 'string', JSON_UNQUOTE(field_value), NULL),
			IF(value_kind = 'number', CAST(JSON_UNQUOTE(field_value) AS DOUBLE), NULL)
		FROM (SELECT o.collection_key, d.index_name, o.owner_id, o.object_key, d.value_kind,
			JSON_EXTRACT(o.value_data, d.json_path) AS field_value FROM storage_objects o
			JOIN storage_index_definitions d ON d.collection_key = o.collection_key WHERE `+predicate+`) AS fields
		WHERE (value_kind = 'string' AND JSON_TYPE(field_value) = 'STRING' AND OCTET_LENGTH(JSON_UNQUOTE(field_value)) <= 256)
		   OR (value_kind = 'number' AND JSON_TYPE(field_value) IN ('INTEGER', 'UNSIGNED INTEGER', 'DOUBLE', 'DECIMAL'))`, args...)
	return err
}

type storagePosition struct {
	Owner string `json:"owner_id"`
	Key   string `json:"key"`
}

type storageQuery struct {
	Index string           `json:"index"`
	Value json.RawMessage  `json:"value,omitempty"`
	Min   *float64         `json:"min,omitempty"`
	Max   *float64         `json:"max,omitempty"`
	Limit int              `json:"limit,omitempty"`
	After *storagePosition `json:"after,omitempty"`
}

type storageResults struct {
	Objects []StorageObject  `json:"objects"`
	Next    *storagePosition `json:"next,omitempty"`
}

func (a *API) queryStorage(w http.ResponseWriter, r *http.Request, user Identity) error {
	collection, owner, err := a.storageScope(r, user)
	if err != nil {
		return err
	}
	var query storageQuery
	if err := ReadJSON(w, r, &query); err != nil {
		return err
	}
	for _, index := range collection.Indexes {
		if query.Index == index.Name {
			page, err := a.store.searchStorage(r.Context(), collection.Key, owner, user.ID, index, query)
			return Respond(w, page, err)
		}
	}
	return ErrInvalid
}

func (s *Store) searchStorage(ctx context.Context, collection, owner, viewer string, index StorageIndex, query storageQuery) (storageResults, error) {
	var result storageResults
	if query.Limit == 0 {
		query.Limit = 32
	}
	if query.Limit < 1 || query.Limit > 64 {
		return result, ErrInvalid
	}
	filter := "i.collection_key = ? AND i.index_name = ? AND " + storageVisible
	args := []any{collection, index.Name, viewer, viewer}
	if owner != "*" {
		filter += " AND i.owner_id = ?"
		args = append(args, owner)
	}
	exact := len(query.Value) != 0 && !bytes.Equal(bytes.TrimSpace(query.Value), []byte("null"))
	if exact {
		if query.Min != nil || query.Max != nil {
			return result, ErrInvalid
		}
		if index.Kind == "string" {
			var value string
			if err := json.Unmarshal(query.Value, &value); err != nil || len(value) > 256 {
				return result, ErrInvalid
			}
			filter += " AND i.text_value = ?"
			args = append(args, []byte(value))
		} else {
			var value float64
			if err := json.Unmarshal(query.Value, &value); err != nil || !finite(value) {
				return result, ErrInvalid
			}
			filter += " AND i.number_value = ?"
			args = append(args, value)
		}
	} else if query.Min != nil || query.Max != nil {
		if index.Kind != "number" || !(NumericRange{Min: query.Min, Max: query.Max}).valid() {
			return result, ErrInvalid
		}
		if query.Min != nil {
			filter += " AND i.number_value >= ?"
			args = append(args, *query.Min)
		}
		if query.Max != nil {
			filter += " AND i.number_value <= ?"
			args = append(args, *query.Max)
		}
	}
	if after := query.After; after != nil {
		if !ValidKey(after.Owner, 64) || !ValidKey(after.Key, 64) || owner != "*" && owner != after.Owner {
			return result, ErrInvalid
		}
		filter += " AND (i.owner_id, i.object_key) > (?, ?)"
		args = append(args, after.Owner, after.Key)
	}
	args = append(args, query.Limit+1)
	rows, err := s.db.QueryContext(ctx, `SELECT o.collection_key, o.owner_id, o.object_key, o.format_version, o.revision, o.value_data,
		o.read_access, o.server_write_only
		FROM storage_index_values i JOIN storage_objects o USING (collection_key, owner_id, object_key)
		WHERE `+filter+" ORDER BY i.owner_id, i.object_key LIMIT ?", args...)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	result.Objects = make([]StorageObject, 0, query.Limit)
	for rows.Next() {
		if len(result.Objects) == query.Limit {
			last := result.Objects[len(result.Objects)-1]
			result.Next = &storagePosition{Owner: last.Owner, Key: last.Key}
			break
		}
		object, err := scanObject(rows)
		if err != nil {
			return result, err
		}
		result.Objects = append(result.Objects, object)
	}
	return result, rows.Err()
}
