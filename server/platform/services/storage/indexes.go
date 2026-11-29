package storage

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

// A registered scalar JSON field. Path uses dot-separated object keys.
type StorageIndex struct {
	Name   string               `json:"name"`
	Path   string               `json:"path"`
	Kind   string               `json:"kind"`
	Filter []StorageIndexFilter `json:"filter,omitempty"`
}

// StorageIndexFilter tests an object value path or a trusted metadata field. The index applies all its
// filters before projecting the indexed field.
type StorageIndexFilter struct {
	Path  string          `json:"path,omitempty"`
	Field string          `json:"field,omitempty"`
	Op    string          `json:"op"`
	Value json.RawMessage `json:"value,omitempty"`
}

const MaxIndexFilters = 8
const maxStorageIndexFilterValueBytes = 1024
const MaxIndexFilterNumberDigits = 256

func ValidateStorageIndexes(indexes []StorageIndex) error {
	if len(indexes) > 16 {
		return fmt.Errorf("%w: a collection supports up to 16 indexes", ErrInvalid)
	}
	names := make(map[string]bool)
	for _, index := range indexes {
		if !keys.Valid(index.Name, 48) || names[index.Name] || (index.Kind != "string" && index.Kind != "number") {
			return fmt.Errorf("%w: invalid or duplicate storage index %q", ErrInvalid, index.Name)
		}
		if !validStorageIndexPath(index.Path) {
			return fmt.Errorf("%w: invalid storage index path %q", ErrInvalid, index.Path)
		}
		if err := ValidateIndexFilters(index.Filter); err != nil {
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
		if !keys.Valid(part, 48) {
			return false
		}
	}
	return true
}

func ValidateIndexFilters(filters []StorageIndexFilter) error {
	if len(filters) > MaxIndexFilters {
		return fmt.Errorf("%w: a storage index supports up to %d filters", ErrInvalid, MaxIndexFilters)
	}
	seen := make(map[[3]string]bool, len(filters))
	for _, condition := range filters {
		key := [3]string{condition.Path, condition.Field, condition.Op}
		if seen[key] || condition.Field == "" && !validStorageIndexPath(condition.Path) ||
			condition.Field != "" && condition.Path != "" {
			return fmt.Errorf("%w: specify one value path or metadata field per filter; duplicate rules are invalid", ErrInvalid)
		}
		seen[key] = true
		if !validStorageIndexFilterOperand(condition.Op, condition.Value) ||
			condition.Field != "" && !validStorageMetadataCondition(condition.Field, condition.Op, condition.Value) {
			return fmt.Errorf("%w: invalid storage index filter operand or operator", ErrInvalid)
		}
	}
	return nil
}

func validStorageMetadataCondition(field, op string, operand json.RawMessage) bool {
	value := bytes.TrimSpace(operand)
	switch field {
	case "owner_id", "key", "revision":
		return op == "exists" || op == "eq" && value[0] == '"'
	case "format_version":
		return op == "exists" || value[0] == '-' || value[0] >= '0' && value[0] <= '9'
	case "read_access":
		if op == "exists" {
			return true
		}
		var access string
		return op == "eq" && json.Unmarshal(value, &access) == nil &&
			(access == "collection" || access == "owner" || access == "server")
	case "server_write_only":
		return op == "exists" || op == "eq" && (bytes.Equal(value, []byte("true")) || bytes.Equal(value, []byte("false")))
	default:
		return false
	}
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
	return validStorageDecimalWidth(value, MaxIndexFilterNumberDigits)
}

func validStorageDecimalWidth(value []byte, digits int) bool {
	// JSONB stores normalized decimals. Bound the expanded width before
	// accepting exponent notation as durable configuration.
	value = bytes.TrimPrefix(value, []byte("-"))
	power := 0
	if exponent := bytes.IndexAny(value, "eE"); exponent >= 0 {
		var err error
		power, err = strconv.Atoi(string(value[exponent+1:]))
		if err != nil || power < -digits || power > digits {
			return false
		}
		value = value[:exponent]
	}
	whole, fraction, _ := bytes.Cut(value, []byte("."))
	return max(1, len(whole)+power)+max(0, len(fraction)-power) <= digits
}

func canonicalStorageIndexFilters(filters []StorageIndexFilter) ([]byte, error) {
	ordered := append(make([]StorageIndexFilter, 0, len(filters)), filters...)
	slices.SortFunc(ordered, func(a, b StorageIndexFilter) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Field, b.Field), cmp.Compare(a.Op, b.Op))
	})
	return json.Marshal(ordered)
}

func storageIndexDefinitionError(err error) error {
	switch postgres.SQLState(err) {
	case "22P02", "22P05", "22003":
		return fmt.Errorf("%w: storage index filter cannot be stored as PostgreSQL JSONB", ErrInvalid)
	default:
		return err
	}
}

func (s Repository) RegisterIndexes(ctx context.Context, collection StorageCollection) error {
	_, err := postgres.InTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, RegisterIndexesTx(ctx, tx, collection)
	})
	return err
}

// RegisterIndexesTx installs and backfills a collection's indexes in the
// caller's transaction.
func RegisterIndexesTx(ctx context.Context, tx *sql.Tx, collection StorageCollection) error {
	if err := ValidateStorageIndexes(collection.Indexes); err != nil {
		return err
	}
	if err := LockScopeTx(ctx, tx, collection.Key, true); err != nil {
		return err
	}
	for _, index := range collection.Indexes {
		path := `$."` + strings.ReplaceAll(index.Path, ".", `"."`) + `"`
		filter, err := canonicalStorageIndexFilters(index.Filter)
		if err != nil {
			return err
		}
		var existingPath, kind string
		var sameFilter bool
		err = tx.QueryRowContext(ctx, `SELECT json_path, value_kind, object_filter = $3::jsonb FROM storage_index_definitions
			WHERE collection_key = $1 AND index_name = $2`, collection.Key, index.Name, filter).Scan(&existingPath, &kind, &sameFilter)
		if err == nil {
			if existingPath != path || kind != index.Kind || !sameFilter {
				return fmt.Errorf("%w: %s.%s differs from its committed index definition", ErrConflict, collection.Key, index.Name)
			}
			continue
		}
		if !postgres.IsMissing(err) {
			return storageIndexDefinitionError(err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO storage_index_definitions
			(collection_key, index_name, json_path, value_kind, object_filter) VALUES ($1, $2, $3, $4, $5::jsonb)`,
			collection.Key, index.Name, path, index.Kind, filter); err != nil {
			return storageIndexDefinitionError(err)
		}
		if err := projectStorageIndex(ctx, tx, "d.collection_key = $1 AND d.index_name = $2", collection.Key, index.Name); err != nil {
			return err
		}
	}
	return nil
}

// An index registration locks a collection exclusively during its backfill.
// Concurrent writers share this lock and maintain every committed definition,
// including fields registered by another host.
func LockScopeTx(ctx context.Context, tx *sql.Tx, collection string, exclusive bool) error {
	clause := "FOR SHARE"
	if exclusive {
		clause = "FOR UPDATE"
	}
	query := "SELECT collection_key FROM storage_index_scopes WHERE collection_key = $1 " + clause
	var key string
	err := tx.QueryRowContext(ctx, query, collection).Scan(&key)
	if !postgres.IsMissing(err) {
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
		SELECT CASE rule->>'field'
			WHEN 'owner_id' THEN to_jsonb(o.owner_id)
			WHEN 'key' THEN to_jsonb(o.object_key)
			WHEN 'revision' THEN to_jsonb(o.revision)
			WHEN 'format_version' THEN to_jsonb(o.format_version)
			WHEN 'read_access' THEN to_jsonb(CASE o.read_access WHEN 0 THEN 'collection' WHEN 1 THEN 'owner' ELSE 'server' END)
			WHEN 'server_write_only' THEN to_jsonb(o.server_write_only)
			ELSE jsonb_path_query_first(o.value_data,
				('strict $."' || replace(rule->>'path', '.', '"."') || '"')::jsonpath, '{}'::jsonb, true)
		END AS actual,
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
	// The full document retains PostgreSQL JSONB precision. Project only
	// bounded scalars so these values also fit our B-tree keys and cursors.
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
			     THEN trim_scale((field_value #>> '{}')::numeric) END AS numeric_value
		FROM fields
	)
	INSERT INTO storage_index_values (collection_key, index_name, owner_id, object_key, text_value, number_value)
		SELECT collection_key, index_name, owner_id, object_key, text_value, numeric_value
		FROM scalar
		WHERE octet_length(text_value) <= 256 OR (
			abs(numeric_value) < 1e1024 AND scale(numeric_value) < 1024
			AND length(translate(numeric_value::text, '.-', '')) <= 1024)`, args...)
	return err
}
