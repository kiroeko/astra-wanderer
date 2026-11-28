package backend

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// A registered scalar JSON field. Path uses dot-separated object keys.
type StorageIndex struct {
	Name   string               `json:"name"`
	Path   string               `json:"path"`
	Kind   string               `json:"kind"`
	Filter []StorageIndexFilter `json:"filter,omitempty"`
}

// StorageIndexFilter tests a single object path. The index applies all its
// filters before projecting the indexed field.
type StorageIndexFilter struct {
	Path  string          `json:"path"`
	Op    string          `json:"op"`
	Value json.RawMessage `json:"value,omitempty"`
}

const maxStorageIndexFilters = 8
const maxStorageIndexFilterValueBytes = 1024
const maxStorageIndexFilterNumberDigits = 256

func ValidateStorageIndexes(indexes []StorageIndex) error {
	if len(indexes) > 16 {
		return fmt.Errorf("%w: a collection supports up to 16 indexes", ErrInvalid)
	}
	names := make(map[string]bool)
	for _, index := range indexes {
		if !ValidKey(index.Name, 48) || names[index.Name] || (index.Kind != "string" && index.Kind != "number") {
			return fmt.Errorf("%w: invalid or duplicate storage index %q", ErrInvalid, index.Name)
		}
		if !validStorageIndexPath(index.Path) {
			return fmt.Errorf("%w: invalid storage index path %q", ErrInvalid, index.Path)
		}
		if err := validateStorageIndexFilters(index.Filter); err != nil {
			return fmt.Errorf("storage index %q: %w", index.Name, err)
		}
		names[index.Name] = true
	}
	return nil
}

func validStorageIndexPath(path string) bool {
	if len(path) > 120 {
		return false
	}
	parts := strings.Split(path, ".")
	if len(parts) > 8 {
		return false
	}
	for _, part := range parts {
		if !ValidKey(part, 48) {
			return false
		}
	}
	return true
}

func validateStorageIndexFilters(filters []StorageIndexFilter) error {
	if len(filters) > maxStorageIndexFilters {
		return fmt.Errorf("%w: a storage index supports up to %d filters", ErrInvalid, maxStorageIndexFilters)
	}
	seen := make(map[[2]string]bool, len(filters))
	for _, condition := range filters {
		key := [2]string{condition.Path, condition.Op}
		if !validStorageIndexPath(condition.Path) || seen[key] {
			return fmt.Errorf("%w: invalid path or duplicate storage index filter", ErrInvalid)
		}
		seen[key] = true
		if !validStorageIndexFilterOperand(condition.Op, condition.Value) {
			return fmt.Errorf("%w: invalid storage index filter operand or operator", ErrInvalid)
		}
	}
	return nil
}

func validStorageIndexFilterOperand(op string, operand json.RawMessage) bool {
	if op == "exists" {
		return len(operand) == 0
	}
	if len(operand) > maxStorageIndexFilterValueBytes || !utf8.Valid(operand) || !json.Valid(operand) {
		return false
	}
	value := bytes.TrimSpace(operand)
	if value[0] == '-' || value[0] >= '0' && value[0] <= '9' {
		switch op {
		case "eq", "lt", "lte", "gt", "gte":
			return validStorageIndexFilterNumber(value)
		}
		return false
	}
	switch op {
	case "eq":
		return value[0] == '"' || value[0] == 't' || value[0] == 'f' || value[0] == 'n'
	default:
		return false
	}
}

func validStorageIndexFilterNumber(value []byte) bool {
	// JSONB stores normalized decimals. Bound the expanded width before
	// accepting exponent notation as durable configuration.
	value = bytes.TrimPrefix(value, []byte("-"))
	power := 0
	if exponent := bytes.IndexAny(value, "eE"); exponent >= 0 {
		var err error
		power, err = strconv.Atoi(string(value[exponent+1:]))
		if err != nil || power < -maxStorageIndexFilterNumberDigits || power > maxStorageIndexFilterNumberDigits {
			return false
		}
		value = value[:exponent]
	}
	whole, fraction, _ := bytes.Cut(value, []byte("."))
	return max(1, len(whole)+power)+max(0, len(fraction)-power) <= maxStorageIndexFilterNumberDigits
}

func canonicalStorageIndexFilters(filters []StorageIndexFilter) ([]byte, error) {
	ordered := append(make([]StorageIndexFilter, 0, len(filters)), filters...)
	slices.SortFunc(ordered, func(a, b StorageIndexFilter) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Op, b.Op))
	})
	return json.Marshal(ordered)
}

func storageIndexDefinitionError(err error) error {
	switch SQLState(err) {
	case "22P02", "22P05", "22003":
		return fmt.Errorf("%w: storage index filter cannot be stored as PostgreSQL JSONB", ErrInvalid)
	default:
		return err
	}
}

func (s *Store) registerStorageIndexes(ctx context.Context, collection StorageCollection) error {
	if err := ValidateStorageIndexes(collection.Indexes); err != nil {
		return err
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := lockStorageScope(ctx, tx, collection.Key, true); err != nil {
			return struct{}{}, err
		}
		for _, index := range collection.Indexes {
			path := `$."` + strings.ReplaceAll(index.Path, ".", `"."`) + `"`
			filter, err := canonicalStorageIndexFilters(index.Filter)
			if err != nil {
				return struct{}{}, err
			}
			var existingPath, kind string
			var sameFilter bool
			err = tx.QueryRowContext(ctx, `SELECT json_path, value_kind, object_filter = $3::jsonb FROM storage_index_definitions
				WHERE collection_key = $1 AND index_name = $2`, collection.Key, index.Name, filter).Scan(&existingPath, &kind, &sameFilter)
			if err == nil {
				if existingPath != path || kind != index.Kind || !sameFilter {
					return struct{}{}, fmt.Errorf("%w: %s.%s differs from its committed index definition", ErrConflict, collection.Key, index.Name)
				}
				continue
			}
			if !IsMissing(err) {
				return struct{}{}, storageIndexDefinitionError(err)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO storage_index_definitions
				(collection_key, index_name, json_path, value_kind, object_filter) VALUES ($1, $2, $3, $4, $5::jsonb)`,
				collection.Key, index.Name, path, index.Kind, filter); err != nil {
				return struct{}{}, storageIndexDefinitionError(err)
			}
			if err := projectStorageIndex(ctx, tx, "d.collection_key = $1 AND d.index_name = $2", collection.Key, index.Name); err != nil {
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
	query := "SELECT collection_key FROM storage_index_scopes WHERE collection_key = $1 " + clause
	var key string
	err := tx.QueryRowContext(ctx, query, collection).Scan(&key)
	if !IsMissing(err) {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO storage_index_scopes (collection_key) VALUES ($1)
		ON CONFLICT (collection_key) DO NOTHING`, collection); err != nil {
		return err
	}
	// The other host may have created the scope while we were waiting to
	// insert. Acquire the requested lock in either case.
	return tx.QueryRowContext(ctx, query, collection).Scan(&key)
}

func refreshStorageIndexValues(ctx context.Context, tx *sql.Tx, collection, owner, key string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM storage_index_values
		WHERE collection_key = $1 AND owner_id = $2 AND object_key = $3`, collection, owner, key); err != nil {
		return err
	}
	return projectStorageIndex(ctx, tx, "o.collection_key = $1 AND o.owner_id = $2 AND o.object_key = $3", collection, owner, key)
}

// A strict object-member path never navigates into arrays. A JSON null is
// still a value, while an absent path produces SQL NULL. Every condition must
// be true. Numeric comparisons retain JSONB numeric precision.
const storageIndexFilterMatches = `(d.object_filter = '[]'::jsonb OR NOT EXISTS (
	SELECT 1 FROM jsonb_array_elements(d.object_filter) AS filters(rule)
	CROSS JOIN LATERAL (
		SELECT jsonb_path_query_first(o.value_data,
			('strict $."' || replace(rule->>'path', '.', '"."') || '"')::jsonpath, '{}'::jsonb, true) AS actual,
			rule->'value' AS expected
	) operand
	WHERE (CASE rule->>'op'
		WHEN 'exists' THEN actual IS NOT NULL
		WHEN 'eq' THEN CASE WHEN jsonb_typeof(actual) = 'string' AND jsonb_typeof(expected) = 'string'
			THEN (actual #>> '{}') COLLATE "C" = (expected #>> '{}') COLLATE "C"
			ELSE actual = expected END
		WHEN 'lt' THEN jsonb_typeof(actual) = 'number' AND jsonb_typeof(expected) = 'number' AND actual < expected
		WHEN 'lte' THEN jsonb_typeof(actual) = 'number' AND jsonb_typeof(expected) = 'number' AND actual <= expected
		WHEN 'gt' THEN jsonb_typeof(actual) = 'number' AND jsonb_typeof(expected) = 'number' AND actual > expected
		WHEN 'gte' THEN jsonb_typeof(actual) = 'number' AND jsonb_typeof(expected) = 'number' AND actual >= expected
		ELSE FALSE
	END) IS NOT TRUE
))`

func projectStorageIndex(ctx context.Context, tx *sql.Tx, predicate string, args ...any) error {
	// JSONB can store numbers beyond the range of the existing double index.
	// Preserve the document and index only values representable by that index.
	_, err := tx.ExecContext(ctx, `WITH fields AS (
		SELECT o.collection_key, d.index_name, o.owner_id, o.object_key, d.value_kind,
			jsonb_path_query_first(o.value_data, ('strict ' || d.json_path)::jsonpath, '{}'::jsonb, true) AS field_value
		FROM storage_objects o JOIN storage_index_definitions d ON d.collection_key = o.collection_key
		WHERE `+predicate+" AND "+storageIndexFilterMatches+`
	), scalar AS (
		SELECT collection_key, index_name, owner_id, object_key,
			CASE WHEN value_kind = 'string' AND jsonb_typeof(field_value) = 'string'
			     THEN convert_to(field_value #>> '{}', 'UTF8') END AS text_value,
			CASE WHEN value_kind = 'number' AND jsonb_typeof(field_value) = 'number'
			     THEN (field_value #>> '{}')::numeric END AS numeric_value
		FROM fields
	)
	INSERT INTO storage_index_values (collection_key, index_name, owner_id, object_key, text_value, number_value)
		SELECT collection_key, index_name, owner_id, object_key, text_value,
			CASE WHEN abs(numeric_value) BETWEEN 2.5e-324 AND 1.7976931348623157e308 THEN numeric_value::double precision
			     WHEN abs(numeric_value) < 2.5e-324 THEN 0 END
		FROM scalar
		WHERE octet_length(text_value) <= 256 OR abs(numeric_value) <= 1.7976931348623157e308`, args...)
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
	return s.searchStoragePage(ctx, collection, owner, viewer, index, query, true, viewer == "")
}

func (s *Store) searchStorageOperatorPage(ctx context.Context, collection, owner string, index StorageIndex, query storageQuery,
	includeSystem bool,
) (storageResults, error) {
	return s.searchStoragePage(ctx, collection, owner, "", index, query, false, includeSystem)
}

func (s *Store) searchStoragePage(ctx context.Context, collection, owner, viewer string, index StorageIndex, query storageQuery,
	includeValues, includeSystem bool,
) (storageResults, error) {
	var result storageResults
	if query.Limit == 0 {
		query.Limit = 32
	}
	if query.Limit < 1 || query.Limit > 64 {
		return result, ErrInvalid
	}
	filter := "i.collection_key = $2 AND i.index_name = $3 AND " + storageVisible
	args := []any{viewer, collection, index.Name}
	bind := func(value any) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args))
	}
	if owner != "*" {
		filter += " AND i.owner_id = " + bind(owner)
	}
	if !includeSystem && viewer == "" {
		filter += " AND i.owner_id <> " + bind(SystemStorageOwner)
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
			filter += " AND i.text_value = " + bind([]byte(value))
		} else {
			var value float64
			if err := json.Unmarshal(query.Value, &value); err != nil || !finite(value) {
				return result, ErrInvalid
			}
			filter += " AND i.number_value = " + bind(value)
		}
	} else if query.Min != nil || query.Max != nil {
		if index.Kind != "number" || !(NumericRange{Min: query.Min, Max: query.Max}).valid() {
			return result, ErrInvalid
		}
		if query.Min != nil {
			filter += " AND i.number_value >= " + bind(*query.Min)
		}
		if query.Max != nil {
			filter += " AND i.number_value <= " + bind(*query.Max)
		}
	}
	if after := query.After; after != nil {
		if !validStorageOwner(after.Owner) || after.Owner == SystemStorageOwner && !includeSystem ||
			!ValidKey(after.Key, 64) || owner != "*" && owner != after.Owner {
			return result, ErrInvalid
		}
		filter += " AND (i.owner_id, i.object_key) > (" + bind(after.Owner) + ", " + bind(after.Key) + ")"
	}
	limit := bind(query.Limit + 1)
	valueColumn := "o.value_data"
	if !includeValues {
		valueColumn = "NULL"
	}
	rows, err := s.db.QueryContext(ctx, `SELECT o.collection_key, o.owner_id, o.object_key, o.format_version, o.revision, `+valueColumn+`,
		o.read_access, o.server_write_only
		FROM storage_index_values i JOIN storage_objects o USING (collection_key, owner_id, object_key)
		WHERE `+filter+" ORDER BY i.owner_id, i.object_key LIMIT "+limit, args...)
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
