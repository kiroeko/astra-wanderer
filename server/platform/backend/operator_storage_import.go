package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/services/storage"
)

const storageImportPermission = "storage.import"
const maxStorageImportBytes = 2 << 20

var errStorageImportTooLarge = &HTTPError{Status: http.StatusRequestEntityTooLarge, Code: "storage_import_too_large",
	Message: "storage import exceeds the document size limit"}

type storageImportInput struct {
	Version   int             `json:"format_version"`
	Objects   json.RawMessage `json:"objects,omitempty"`
	CSV       *string         `json:"csv,omitempty"`
	Revisions []string        `json:"revisions,omitempty"`
	Digest    string          `json:"preview_digest,omitempty"`
	Reason    string          `json:"reason,omitempty"`
}

type storageImportPolicy struct {
	Read  string `json:"read"`
	Write string `json:"write"`
}

type storageImportObject struct {
	StorageObjectRef
	Value  json.RawMessage      `json:"value"`
	Policy *storageImportPolicy `json:"policy,omitempty"`
}

type storageImportPlan struct {
	rows        []storageImportObject
	writes      []StorageWriteRequest
	prepared    []storage.PreparedWrite
	targets     []storageBatchTarget
	accounts    []string
	collections []string
}

type storageImportPreview struct {
	Objects []operatorStorageReceipt `json:"objects"`
	Digest  string                   `json:"preview_digest"`
}

type storageImportReceipt struct {
	Revisions []string `json:"revisions"`
}

func (a *API) registerOperatorStorageImport() {
	slots := make(chan struct{}, 4)
	for _, preview := range []bool{true, false} {
		path := "POST /v1/admin/storage/import"
		if preview {
			path += "/preview"
		}
		a.handleWithin(path, 15*time.Second, func(w http.ResponseWriter, r *http.Request) error {
			actor, err := a.authenticate(r, "operator")
			if err != nil {
				return err
			}
			rights, err := operatorStorageAccess(r.Context(), a.store.db, actor)
			if err != nil {
				return err
			}
			if !rights.canImport() {
				return ErrForbidden
			}
			if r.URL.RawQuery != "" {
				return ErrInvalid
			}
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			default:
				return errRateLimited
			}
			input, err := readStorageImport(w, r)
			if err != nil {
				return err
			}
			plan, err := a.prepareStorageImport(input, actor.ID, rights)
			if err != nil {
				return err
			}
			if preview {
				if input.Revisions != nil || input.Digest != "" || input.Reason != "" {
					return ErrInvalid
				}
				result, err := a.store.previewStorageImport(r.Context(), actor, plan)
				return Respond(w, result, err)
			}
			_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
			access, ok := tokenHash(token)
			if !ok {
				return ErrUnauthorized
			}
			permission := scopedStoragePermission
			if rights.canImportGlobally() {
				permission = storageImportPermission
			}
			result, err := a.store.applyStorageImport(r.Context(), actor, access, permission, r.Header.Get("Idempotency-Key"), input, plan)
			return Respond(w, result, err)
		})
	}
}

func readStorageImport(w http.ResponseWriter, r *http.Request) (storageImportInput, error) {
	var input storageImportInput
	if r.ContentLength > maxStorageImportBytes {
		return input, errStorageImportTooLarge
	}
	decoder := json.NewDecoder(limitHTTPRequestBody(w, r, maxStorageImportBytes))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&input)
	if err == nil {
		err = decoder.Decode(new(any))
		hasJSON, hasCSV := len(input.Objects) != 0, input.CSV != nil
		if err == io.EOF && input.Version == storageFormat && hasJSON != hasCSV {
			return input, nil
		}
	}
	var limit *http.MaxBytesError
	if errors.As(err, &limit) {
		return input, errStorageImportTooLarge
	}
	return input, ErrInvalid
}

func storageImportRowError(row int, message string) error {
	return &HTTPError{Status: http.StatusUnprocessableEntity, Code: "storage_import_invalid",
		Message: fmt.Sprintf("storage import row %d: %s", row+1, message)}
}

func storageImportRows(input storageImportInput) ([]storageImportObject, error) {
	rows := make([]storageImportObject, 0)
	if input.CSV == nil {
		decoder := json.NewDecoder(bytes.NewReader(input.Objects))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&rows); err != nil {
			return nil, ErrInvalid
		}
		return rows, nil
	}
	reader := csv.NewReader(strings.NewReader(strings.TrimPrefix(*input.CSV, "\ufeff")))
	header, err := reader.Read()
	if err != nil || !slices.Equal(header, []string{"collection", "owner_id", "key", "read", "write", "value"}) {
		return nil, ErrInvalid
	}
	for {
		record, err := reader.Read()
		if err == io.EOF {
			return rows, nil
		}
		if err != nil || len(rows) == maxStorageBatch {
			return nil, storageImportRowError(len(rows), "invalid CSV row or too many objects")
		}
		row := storageImportObject{StorageObjectRef: StorageObjectRef{Collection: record[0], Owner: record[1], Key: record[2]},
			Value: json.RawMessage(record[5])}
		if record[3] != "" || record[4] != "" {
			row.Policy = &storageImportPolicy{Read: record[3], Write: record[4]}
		}
		rows = append(rows, row)
	}
}

func (p storageImportPolicy) toStoragePolicy() (*StoragePolicy, error) {
	policy := &StoragePolicy{}
	switch p.Read {
	case "collection":
		policy.Read = StorageReadCollection
	case "owner":
		policy.Read = StorageReadOwner
	case "server":
		policy.Read = StorageReadServer
	default:
		return nil, ErrInvalid
	}
	switch p.Write {
	case "collection":
	case "server":
		policy.ServerWriteOnly = true
	default:
		return nil, ErrInvalid
	}
	return policy, nil
}

func (a *API) prepareStorageImport(input storageImportInput, actor string, rights operatorStorageRights) (storageImportPlan, error) {
	rows, err := storageImportRows(input)
	if err != nil {
		return storageImportPlan{}, err
	}
	if len(rows) == 0 || len(rows) > maxStorageBatch || input.Revisions != nil && len(input.Revisions) != len(rows) {
		return storageImportPlan{}, ErrInvalid
	}
	plan := storageImportPlan{rows: rows, writes: make([]StorageWriteRequest, len(rows)), targets: make([]storageBatchTarget, len(rows)),
		prepared: make([]storage.PreparedWrite, len(rows)), accounts: []string{actor}}
	for i, row := range rows {
		ref := row.StorageObjectRef
		if !ref.Valid() {
			return storageImportPlan{}, storageImportRowError(i, "invalid collection, owner or key")
		}
		if !rights.canImportTarget(ref.Collection, ref.Owner) {
			return storageImportPlan{}, ErrForbidden
		}
		collection, ok := a.collections[ref.Collection]
		if !ok {
			return storageImportPlan{}, storageImportRowError(i, "collection is not registered")
		}
		write := StorageWriteRequest{Collection: collection, Owner: ref.Owner, Key: ref.Key, Value: row.Value}
		if row.Policy != nil {
			write.Policy, err = row.Policy.toStoragePolicy()
			if err != nil {
				return storageImportPlan{}, storageImportRowError(i, "unknown player access policy")
			}
		}
		if input.Revisions != nil {
			write.Revision = input.Revisions[i]
			if !rights.canImportWrite(write) {
				return storageImportPlan{}, ErrForbidden
			}
		}
		prepared, err := storage.PrepareWrite(write)
		if !utf8.Valid(write.Value) || err != nil {
			return storageImportPlan{}, storageImportRowError(i, "invalid value, revision or policy")
		}
		plan.writes[i], plan.targets[i] = write, storageBatchTarget{Ref: ref, InputIndex: i}
		plan.prepared[i] = prepared
		if ref.Owner != SystemStorageOwner {
			plan.accounts = append(plan.accounts, ref.Owner)
		}
		plan.collections = append(plan.collections, ref.Collection)
	}
	if err := storage.SortTargets(plan.targets); err != nil {
		return storageImportPlan{}, err
	}
	slices.Sort(plan.accounts)
	plan.accounts = slices.Compact(plan.accounts)
	slices.Sort(plan.collections)
	plan.collections = slices.Compact(plan.collections)
	return plan, nil
}

func (plan storageImportPlan) digest(actor string, revisions []string) (string, error) {
	encoded, err := json.Marshal(struct {
		Actor     string
		Rows      []storageImportObject
		Revisions []string
	}{actor, plan.rows, revisions})
	if err != nil {
		return "", ErrInvalid
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

func (s *Store) previewStorageImport(ctx context.Context, actor Identity, plan storageImportPlan) (storageImportPreview, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return storageImportPreview{}, err
	}
	defer tx.Rollback()
	rights, err := operatorStorageAccess(ctx, tx, actor)
	if err != nil {
		return storageImportPreview{}, err
	}
	if !rights.canImport() {
		return storageImportPreview{}, ErrForbidden
	}
	n := len(plan.rows)
	collections, owners, keys, values := make([]string, n), make([]string, n), make([]string, n), make([]string, n)
	for i, row := range plan.rows {
		if !rights.canImportTarget(row.Collection, row.Owner) {
			return storageImportPreview{}, ErrForbidden
		}
		collections[i], owners[i], keys[i], values[i] = row.Collection, row.Owner, row.Key, string(row.Value)
	}
	rows, err := tx.QueryContext(ctx, `SELECT COALESCE(o.revision, ''), a.id IS NOT NULL OR target.owner_id = $5,
		CASE WHEN o.revision IS NULL THEN (SELECT COUNT(*) FROM storage_objects existing
			WHERE existing.collection_key = target.collection_key AND existing.owner_id = target.owner_id) ELSE 0 END,
		jsonb_typeof(target.value::jsonb) = 'object'
		FROM unnest($1::varchar[], $2::varchar[], $3::varchar[], $4::text[]) WITH ORDINALITY
			AS target(collection_key, owner_id, object_key, value, position)
		LEFT JOIN accounts a ON a.id = target.owner_id AND a.deletion_requested_at IS NULL
		LEFT JOIN storage_objects o USING (collection_key, owner_id, object_key)
		ORDER BY target.position`, collections, owners, keys, values, SystemStorageOwner)
	if err != nil {
		return storageImportPreview{}, previewStorageImportError(err)
	}
	defer rows.Close()
	result := storageImportPreview{Objects: make([]operatorStorageReceipt, 0, n)}
	revisions := make([]string, n)
	creates := make(map[StorageObjectRef]int)
	for i := 0; rows.Next(); i++ {
		var exists, validValue bool
		var existing int
		if err := rows.Scan(&revisions[i], &exists, &existing, &validValue); err != nil {
			return storageImportPreview{}, err
		}
		write := plan.writes[i]
		write.Revision = revisions[i]
		if !rights.canImportWrite(write) {
			return storageImportPreview{}, ErrForbidden
		}
		if !exists || !validValue {
			return storageImportPreview{}, storageImportRowError(i, "owner does not exist or value cannot be stored")
		}
		ref := plan.rows[i].StorageObjectRef
		if write.Revision == "" {
			scope := StorageObjectRef{Collection: ref.Collection, Owner: ref.Owner}
			creates[scope]++
			if existing+creates[scope] > maxObjectsPerOwner {
				return storageImportPreview{}, storageImportRowError(i, "collection capacity for this owner would be exceeded")
			}
		}
		result.Objects = append(result.Objects, operatorStorageReceipt{StorageObjectRef: ref, Revision: revisions[i]})
	}
	if err := rows.Err(); err != nil {
		return storageImportPreview{}, previewStorageImportError(err)
	}
	if len(result.Objects) != n {
		return storageImportPreview{}, errors.New("storage import preview did not match submitted rows")
	}
	result.Digest, err = plan.digest(actor.ID, revisions)
	if err != nil {
		return storageImportPreview{}, err
	}
	return result, tx.Commit()
}

func previewStorageImportError(err error) error {
	switch SQLState(err) {
	case "22P05", "22003", "22P02":
		return &HTTPError{Status: http.StatusUnprocessableEntity, Code: "storage_import_invalid",
			Message: "storage import contains a value unsupported by PostgreSQL JSONB"}
	default:
		return err
	}
}

func (s *Store) applyStorageImport(ctx context.Context, actor Identity, access [32]byte, permission, requestKey string,
	input storageImportInput, plan storageImportPlan,
) (storageImportReceipt, error) {
	if len(input.Revisions) != len(plan.rows) || len(input.Digest) != sha256.Size*2 {
		return storageImportReceipt{}, ErrInvalid
	}
	digest, err := plan.digest(actor.ID, input.Revisions)
	if err != nil || digest != input.Digest {
		return storageImportReceipt{}, ErrConflict
	}
	var objects storage.BatchWriter
	guard := func(tx *sql.Tx) error {
		var err error
		objects, err = storage.LockBatchTx(ctx, tx, plan.targets)
		if err != nil {
			return err
		}
		if err := lockAccounts(ctx, tx, plan.accounts...); err != nil {
			return err
		}
		rights, err := s.lockOperatorStorageAccess(ctx, tx, actor, access)
		if err != nil {
			return err
		}
		for _, write := range plan.writes {
			if !rights.canImportWrite(write) {
				return ErrForbidden
			}
		}
		return nil
	}
	change := func(_ *sql.Tx) (storageImportReceipt, error) {
		receipt := storageImportReceipt{Revisions: make([]string, len(plan.writes))}
		for _, target := range plan.targets {
			object, err := objects.Put(ctx, plan.prepared[target.InputIndex])
			if err != nil {
				return storageImportReceipt{}, err
			}
			receipt.Revisions[target.InputIndex] = object.Revision
		}
		return receipt, nil
	}
	audit := struct {
		Objects     int      `json:"objects"`
		Collections []string `json:"collections"`
	}{len(plan.rows), plan.collections}
	return recordOperatorChangeWithFingerprint(ctx, s, actor, permission, requestKey, "import_storage_objects", "storage",
		input.Reason, audit, []byte(digest), nil, change, guard)
}
