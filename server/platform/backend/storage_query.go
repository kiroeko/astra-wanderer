package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"time"
)

const maxStorageQueryConditions = 8
const maxStorageQuerySorts = 2
const maxStorageQueryNumberDigits = 1024
const storageIndexQueryTimeout = 4 * time.Second

type storageCondition struct {
	Index string          `json:"index"`
	Value json.RawMessage `json:"value,omitempty"`
	Min   json.RawMessage `json:"min,omitempty"`
	Max   json.RawMessage `json:"max,omitempty"`
}

type storageSort struct {
	Index      string `json:"index"`
	Descending bool   `json:"descending,omitempty"`
}

type storageQuery struct {
	// Index and its operands provide the single-field shorthand. All adds
	// required predicates and Any adds a group of alternative predicates.
	Index string             `json:"index,omitempty"`
	Value json.RawMessage    `json:"value,omitempty"`
	Min   json.RawMessage    `json:"min,omitempty"`
	Max   json.RawMessage    `json:"max,omitempty"`
	All   []storageCondition `json:"all,omitempty"`
	Any   []storageCondition `json:"any,omitempty"`
	Order []storageSort      `json:"order,omitempty"`
	Limit int                `json:"limit,omitempty"`
	After string             `json:"after,omitempty"`
}

type storageResults struct {
	Objects []StorageObject `json:"objects"`
	Next    string          `json:"next,omitempty"`
}

type storageIndexScope struct {
	Collection    string
	Owner         string
	Actor         string
	Viewer        string
	IncludeSystem bool
	Operator      bool
	Scoped        bool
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
	scope := storageIndexScope{Collection: collection.Key, Owner: owner, Actor: user.ID, Viewer: user.ID}
	hookScope := StorageScopeHookInput{Collection: collection.Key, Owner: owner}
	page, err := runGameREST(a, r, user, "storage.query", StorageIndexHookInput{hookScope, query},
		func(ctx context.Context, input StorageIndexHookInput) (StorageIndexHookResults, error) {
			if input.StorageScopeHookInput != hookScope || !sameStorageQueryFields(query, input.Query) {
				return storageResults{}, ErrInvalid
			}
			read, cancel := context.WithTimeout(ctx, storageIndexQueryTimeout)
			defer cancel()
			return queryStorageIndexPage(read, a.store.db, scope, collection.Indexes, input.Query, ErrInvalid)
		})
	return Respond(w, page, err)
}

func sameStorageQueryFields(first, next storageQuery) bool {
	sameIndex := func(a, b storageCondition) bool { return a.Index == b.Index }
	return first.Index == next.Index && first.After == next.After && slices.Equal(first.Order, next.Order) &&
		slices.EqualFunc(first.All, next.All, sameIndex) && slices.EqualFunc(first.Any, next.Any, sameIndex)
}

func storageOperand(raw json.RawMessage) json.RawMessage {
	raw = bytes.TrimSpace(raw)
	if bytes.Equal(raw, []byte("null")) {
		return nil
	}
	return raw
}

func validStorageQueryNumber(raw []byte) bool {
	return len(raw) > 0 && len(raw) <= maxStorageQueryNumberDigits+16 &&
		(raw[0] == '-' || raw[0] >= '0' && raw[0] <= '9') &&
		json.Valid(raw) && validStorageDecimalWidth(raw, maxStorageQueryNumberDigits)
}

type storagePredicate struct {
	kind    string
	compare string
	value   any
}

func prepareStoragePredicate(condition storageCondition, declared map[string]string, unknown error) ([]storagePredicate, error) {
	if !ValidKey(condition.Index, 48) {
		return nil, ErrInvalid
	}
	kind, found := declared[condition.Index]
	if !found {
		return nil, unknown
	}
	exact, low, high := storageOperand(condition.Value), storageOperand(condition.Min), storageOperand(condition.Max)
	predicate := func(compare string, value any) storagePredicate {
		return storagePredicate{kind: kind, compare: compare, value: value}
	}
	if len(exact) > 0 {
		if len(low) > 0 || len(high) > 0 {
			return nil, ErrInvalid
		}
		if kind == "string" {
			var value string
			if err := json.Unmarshal(exact, &value); err != nil || len(value) > 256 {
				return nil, ErrInvalid
			}
			return []storagePredicate{predicate("=", []byte(value))}, nil
		}
		if !validStorageQueryNumber(exact) {
			return nil, ErrInvalid
		}
		return []storagePredicate{predicate("=", string(exact))}, nil
	}
	if len(low) == 0 && len(high) == 0 {
		return []storagePredicate{predicate("", nil)}, nil
	}
	if kind != "number" || len(low) > 0 && !validStorageQueryNumber(low) || len(high) > 0 && !validStorageQueryNumber(high) {
		return nil, ErrInvalid
	}
	if len(low) > 0 && len(high) > 0 {
		min, _ := new(big.Rat).SetString(string(low))
		max, _ := new(big.Rat).SetString(string(high))
		if min.Cmp(max) > 0 {
			return nil, ErrInvalid
		}
	}
	bounds := make([]storagePredicate, 0, 2)
	if len(low) > 0 {
		bounds = append(bounds, predicate(">=", string(low)))
	}
	if len(high) > 0 {
		bounds = append(bounds, predicate("<=", string(high)))
	}
	return bounds, nil
}

type storageIndexCursor struct {
	Query  [32]byte
	Values []*string
	Owner  string
	Key    string
}

// At most two 1024-digit decimals or two 256-byte strings. Each string byte
// can take up to six encoded JSON bytes when it is escaped.
const maxStorageIndexCursorBytes = 2*256*6 + 512

func storageCursorQueryHash(scope storageIndexScope, query storageQuery) [32]byte {
	query.After = ""
	// ReadJSON and preparation already validated every raw operand.
	request, _ := json.Marshal(struct {
		Scope storageIndexScope
		Query storageQuery
	}{scope, query})
	return sha256.Sum256(request)
}

func encodeStorageIndexCursor(cursor storageIndexCursor) string {
	value, _ := json.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(value)
}

func parseStorageIndexCursor(encoded string, hash [32]byte, scope storageIndexScope, sorts []storageSort, declared map[string]string) (storageIndexCursor, error) {
	var cursor storageIndexCursor
	if len(encoded) > base64.RawURLEncoding.EncodedLen(maxStorageIndexCursorBytes) {
		return cursor, ErrInvalid
	}
	value, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || json.Unmarshal(value, &cursor) != nil || cursor.Query != hash ||
		!validStorageOwner(cursor.Owner) || !ValidKey(cursor.Key, 64) ||
		cursor.Owner == SystemStorageOwner && !scope.IncludeSystem ||
		scope.Owner != "*" && cursor.Owner != scope.Owner || len(cursor.Values) != len(sorts) {
		return storageIndexCursor{}, ErrInvalid
	}
	for i, value := range cursor.Values {
		if value == nil {
			continue
		}
		if declared[sorts[i].Index] == "number" && !validStorageQueryNumber([]byte(*value)) ||
			declared[sorts[i].Index] == "string" && len(*value) > 256 {
			return storageIndexCursor{}, ErrInvalid
		}
	}
	return cursor, nil
}

func storageIndexColumn(alias, kind string) string {
	if kind == "number" {
		return alias + ".number_value"
	}
	return alias + ".text_value"
}

func storageIndexMatch(alias, name string) string {
	return "(" + alias + ".collection_key, " + alias + ".owner_id, " + alias + ".object_key) = " +
		"(o.collection_key, o.owner_id, o.object_key) AND " + alias + ".index_name = " + name
}

func storageKeyset(columns []string, sorts []storageSort, values []string, afterPair string) string {
	alternatives := make([]string, 0, len(sorts)+1)
	prefix := ""
	for i, column := range columns {
		if values[i] == "" {
			prefix += column + " IS NULL AND "
			continue
		}
		compare := " > "
		if sorts[i].Descending {
			compare = " < "
		}
		alternatives = append(alternatives, "("+prefix+"("+column+compare+values[i]+" OR "+column+" IS NULL))")
		prefix += column + " = " + values[i] + " AND "
	}
	alternatives = append(alternatives, "("+prefix+afterPair+")")
	return "(" + strings.Join(alternatives, " OR ") + ")"
}

func queryStorageIndexPage(ctx context.Context, db operatorStorageReader, scope storageIndexScope, indexes []StorageIndex, query storageQuery,
	unknown error,
) (storageResults, error) {
	var result storageResults
	if query.Limit == 0 {
		query.Limit = 32
	}
	if query.Limit < 1 || query.Limit > 64 || len(query.Order) > maxStorageQuerySorts ||
		len(query.All)+len(query.Any) > maxStorageQueryConditions ||
		query.Index != "" && len(query.All)+len(query.Any) == maxStorageQueryConditions ||
		query.Index == "" && len(query.All)+len(query.Any)+len(query.Order) == 0 {
		return result, ErrInvalid
	}
	declared := make(map[string]string, len(indexes))
	for _, index := range indexes {
		declared[index.Name] = index.Kind
	}
	for i, order := range query.Order {
		if !ValidKey(order.Index, 48) || i > 0 && order.Index == query.Order[0].Index {
			return result, ErrInvalid
		}
		if _, found := declared[order.Index]; !found {
			return result, unknown
		}
	}
	args := []any{scope.Viewer, scope.Collection}
	bind := func(value any) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args))
	}
	bindValue := func(kind string, value any) string {
		placeholder := bind(value)
		if kind == "number" {
			return "(" + placeholder + "::text)::numeric"
		}
		return placeholder
	}
	predicateSQL := func(alias string, predicates []storagePredicate) string {
		sql := ""
		for _, predicate := range predicates {
			if predicate.compare != "" {
				sql += " AND " + storageIndexColumn(alias, predicate.kind) + " " + predicate.compare + " " + bindValue(predicate.kind, predicate.value)
			}
		}
		return sql
	}

	filter := "o.collection_key = $2 AND " + storageVisible
	if scope.Owner != "*" {
		filter += " AND o.owner_id = " + bind(scope.Owner)
	}
	if !scope.IncludeSystem && scope.Viewer == "" {
		filter += " AND o.owner_id <> '@system'"
	}
	from := "storage_objects o"
	aliases := make(map[string]string)
	joinIndex := func(name string, optional bool) string {
		alias := aliases[name]
		if alias == "" {
			alias = fmt.Sprintf("i%d", len(aliases))
			aliases[name] = alias
			if optional {
				from += " LEFT"
			}
			from += " JOIN storage_index_values " + alias + " ON " + storageIndexMatch(alias, bind(name))
		}
		return alias
	}
	all := query.All
	if query.Index != "" {
		all = append([]storageCondition{{Index: query.Index, Value: query.Value, Min: query.Min, Max: query.Max}}, all...)
	} else if len(storageOperand(query.Value))+len(storageOperand(query.Min))+len(storageOperand(query.Max)) != 0 {
		return result, ErrInvalid
	}
	for _, condition := range all {
		predicates, err := prepareStoragePredicate(condition, declared, unknown)
		if err != nil {
			return result, err
		}
		filter += predicateSQL(joinIndex(condition.Index, false), predicates)
	}
	if len(query.Any) > 0 {
		alternatives := make([]string, 0, len(query.Any))
		for _, condition := range query.Any {
			predicates, err := prepareStoragePredicate(condition, declared, unknown)
			if err != nil {
				return result, err
			}
			match := storageIndexMatch("v", bind(condition.Index))
			alternatives = append(alternatives, "EXISTS (SELECT 1 FROM storage_index_values v WHERE "+
				match+predicateSQL("v", predicates)+")")
		}
		filter += " AND (" + strings.Join(alternatives, " OR ") + ")"
	}

	selectValues := ""
	orderBy := ""
	columns := make([]string, 0, len(query.Order))
	for _, order := range query.Order {
		kind := declared[order.Index]
		column := storageIndexColumn(joinIndex(order.Index, true), kind)
		columns = append(columns, column)
		if kind == "number" {
			selectValues += ", " + column + "::text"
		} else {
			selectValues += ", convert_from(" + column + ", 'UTF8')"
		}
		direction := " ASC"
		if order.Descending {
			direction = " DESC"
		}
		orderBy += column + direction + " NULLS LAST, "
	}
	hash := storageCursorQueryHash(scope, query)
	if query.After != "" {
		cursor, err := parseStorageIndexCursor(query.After, hash, scope, query.Order, declared)
		if err != nil {
			return result, err
		}
		values := make([]string, len(columns))
		for i, value := range cursor.Values {
			if value != nil {
				kind := declared[query.Order[i].Index]
				if kind == "number" {
					values[i] = bindValue(kind, *value)
				} else {
					values[i] = bindValue(kind, []byte(*value))
				}
			}
		}
		after := "(o.owner_id, o.object_key) > (" + bind(cursor.Owner) + ", " + bind(cursor.Key) + ")"
		filter += " AND " + storageKeyset(columns, query.Order, values, after)
	}

	valueColumn := "o.value_data"
	if scope.Operator {
		valueColumn = "NULL"
	}
	limit := bind(query.Limit + 1)
	rows, err := db.QueryContext(ctx, "SELECT o.collection_key, o.owner_id, o.object_key, o.format_version, o.revision, "+
		valueColumn+", o.read_access, o.server_write_only"+selectValues+" FROM "+from+
		" WHERE "+filter+" ORDER BY "+orderBy+"o.owner_id, o.object_key LIMIT "+limit, args...)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	result.Objects = make([]StorageObject, 0, query.Limit)
	cursor := storageIndexCursor{Query: hash, Values: make([]*string, len(columns))}
	extra := make([]any, len(columns))
	for i := range extra {
		extra[i] = &cursor.Values[i]
	}
	for rows.Next() {
		if len(result.Objects) == query.Limit {
			result.Next = encodeStorageIndexCursor(cursor)
			break
		}
		object, err := scanObjectWithColumns(rows, extra...)
		if err != nil {
			return storageResults{}, err
		}
		result.Objects = append(result.Objects, object)
		cursor.Owner, cursor.Key = object.Owner, object.Key
	}
	return result, rows.Err()
}
