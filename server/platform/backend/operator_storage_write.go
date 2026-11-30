package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/services/storage"
)

const (
	operatorStorageWrite  = "write_storage_object"
	operatorStorageDelete = "delete_storage_object"
)

type operatorStoragePolicy struct {
	Read            StorageReadAccess `json:"read_access"`
	ServerWriteOnly bool              `json:"server_write_only"`
}

type operatorStorageValue struct {
	Revision *string         `json:"revision"`
	Value    json.RawMessage `json:"value"`
	Reason   string          `json:"reason"`
	Policy   *struct {
		Read            *StorageReadAccess `json:"read_access"`
		ServerWriteOnly *bool              `json:"server_write_only"`
	} `json:"policy,omitempty"`
}

type operatorStorageRemoval struct {
	Revision string `json:"revision"`
	Reason   string `json:"reason"`
}

type operatorStorageChange struct {
	StorageObjectRef
	Action   string                 `json:"action"`
	Revision string                 `json:"revision"`
	Value    json.RawMessage        `json:"value,omitempty"`
	Reason   string                 `json:"reason"`
	Policy   *operatorStoragePolicy `json:"policy,omitempty"`
}

type operatorStorageReceipt struct {
	StorageObjectRef
	Revision string `json:"revision"`
}

type operatorStorageAudit struct {
	StorageObjectRef
	Reason           string                 `json:"reason"`
	RequestKey       string                 `json:"request_key"`
	PreviousRevision string                 `json:"previous_revision,omitempty"`
	Revision         string                 `json:"revision,omitempty"`
	Policy           *operatorStoragePolicy `json:"policy,omitempty"`
}

func (a *API) registerOperatorStorageWrites() {
	const object = "/v1/admin/storage/objects/{collection}/{owner}/{key}"
	a.operatorSession("PUT "+object, a.writeOperatorStorageObject)
	a.operator("DELETE "+object, "storage.delete", a.deleteOperatorStorageObject)
}

func (a *API) operatorStorageTarget(r *http.Request) (StorageObjectRef, StorageCollection, error) {
	ref := StorageObjectRef{Collection: r.PathValue("collection"), Owner: r.PathValue("owner"), Key: r.PathValue("key")}
	if !ref.Valid() {
		return ref, StorageCollection{}, ErrInvalid
	}
	collection, ok := a.collections[ref.Collection]
	if !ok {
		return ref, StorageCollection{}, ErrNotFound
	}
	return ref, collection, nil
}

func (a *API) writeOperatorStorageObject(w http.ResponseWriter, r *http.Request, actor Identity) error {
	rights, err := operatorStorageAccess(r.Context(), a.store.db, actor)
	if err != nil {
		return err
	}
	if !rights.canUpdate(r.PathValue("collection")) || r.PathValue("owner") == SystemStorageOwner && !rights.canCreate() {
		return ErrForbidden
	}
	ref, collection, err := a.operatorStorageTarget(r)
	if err != nil {
		return err
	}
	var input operatorStorageValue
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	if input.Revision == nil {
		return ErrInvalid
	}
	change := operatorStorageChange{StorageObjectRef: ref, Action: operatorStorageWrite,
		Revision: *input.Revision, Value: input.Value, Reason: input.Reason}
	if policy := input.Policy; policy != nil {
		if policy.Read == nil || policy.ServerWriteOnly == nil {
			return ErrInvalid
		}
		change.Policy = &operatorStoragePolicy{Read: *policy.Read, ServerWriteOnly: *policy.ServerWriteOnly}
	}
	if !rights.has("storage.write") && (change.Revision == "" || change.Policy != nil) {
		return ErrForbidden
	}
	access, err := requestBearerHash(r)
	if err != nil {
		return err
	}
	receipt, err := a.store.changeOperatorStorageObject(r.Context(), actor, access, r.Header.Get("Idempotency-Key"), collection, change)
	return Respond(w, receipt, err)
}

func (a *API) deleteOperatorStorageObject(w http.ResponseWriter, r *http.Request, actor Identity) error {
	ref, collection, err := a.operatorStorageTarget(r)
	if err != nil {
		return err
	}
	var input operatorStorageRemoval
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	change := operatorStorageChange{StorageObjectRef: ref, Action: operatorStorageDelete,
		Revision: input.Revision, Reason: input.Reason}
	access, err := requestBearerHash(r)
	if err != nil {
		return err
	}
	_, err = a.store.changeOperatorStorageObject(r.Context(), actor, access, r.Header.Get("Idempotency-Key"), collection, change)
	return emptyResponse(w, err)
}

func (s *Store) changeOperatorStorageObject(ctx context.Context, actor Identity, access [32]byte, requestKey string,
	collection StorageCollection, change operatorStorageChange) (operatorStorageReceipt, error) {
	change.Reason = strings.TrimSpace(change.Reason)
	if !ValidKey(requestKey, 64) || !validOperatorReason(change.Reason) {
		return operatorStorageReceipt{}, ErrInvalid
	}
	deleting := change.Action == operatorStorageDelete
	write := StorageWriteRequest{Collection: collection, Owner: change.Owner, Key: change.Key,
		Revision: change.Revision, Value: change.Value}
	if policy := change.Policy; policy != nil {
		write.Policy = &StoragePolicy{Read: policy.Read, ServerWriteOnly: policy.ServerWriteOnly}
	}
	var prepared storage.PreparedWrite
	if deleting {
		if !validObjectRevision(change.Revision) {
			return operatorStorageReceipt{}, ErrInvalid
		}
	} else {
		var err error
		prepared, err = storage.PrepareWrite(write)
		if err != nil {
			return operatorStorageReceipt{}, err
		}
	}
	encoded, err := json.Marshal(change)
	if err != nil {
		return operatorStorageReceipt{}, err
	}
	digest := sha256.Sum256(encoded)
	return InTx(ctx, s, func(tx *sql.Tx) (operatorStorageReceipt, error) {
		objects, err := storage.LockBatchTx(ctx, tx, []storageBatchTarget{{Ref: change.StorageObjectRef}})
		if err != nil {
			return operatorStorageReceipt{}, err
		}
		// Taking the actor and owner locks in account order coordinates the
		// receipt, per-owner create quotas and transactions with crossed owners.
		accounts := []string{actor.ID}
		if change.Owner != SystemStorageOwner {
			accounts = append(accounts, change.Owner)
		}
		slices.Sort(accounts)
		if err := lockAccounts(ctx, tx, slices.Compact(accounts)...); err != nil {
			return operatorStorageReceipt{}, err
		}
		rights, err := s.lockOperatorStorageAccess(ctx, tx, actor, access)
		if err != nil {
			return operatorStorageReceipt{}, err
		}
		if deleting && !rights.canDelete() || !deleting && !rights.canWrite(write) {
			return operatorStorageReceipt{}, ErrForbidden
		}
		receipt := operatorStorageReceipt{StorageObjectRef: change.StorageObjectRef}
		var previous []byte
		err = tx.QueryRowContext(ctx, `SELECT payload_hash, result_revision FROM operator_storage_receipts
			WHERE actor_id = $1 AND request_key = $2`, actor.ID, requestKey).Scan(&previous, &receipt.Revision)
		if err == nil {
			if !bytes.Equal(previous, digest[:]) {
				return operatorStorageReceipt{}, ErrConflict
			}
			return receipt, nil
		}
		if !IsMissing(err) {
			return operatorStorageReceipt{}, err
		}
		if deleting {
			if err := objects.Delete(ctx, StorageDeleteRequest{StorageObjectRef: change.StorageObjectRef, Revision: change.Revision}); err != nil {
				return operatorStorageReceipt{}, err
			}
		} else {
			object, err := objects.Put(ctx, prepared)
			if err != nil {
				return operatorStorageReceipt{}, err
			}
			receipt.Revision = object.Revision
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO operator_storage_receipts (actor_id, request_key, payload_hash, result_revision)
			VALUES ($1, $2, $3, $4)`, actor.ID, requestKey, digest[:], receipt.Revision); err != nil {
			return operatorStorageReceipt{}, err
		}
		return receipt, writeCompletedAudit(ctx, tx, actor.ID, change.Action, change.Owner, operatorStorageAudit{
			StorageObjectRef: change.StorageObjectRef, Reason: change.Reason, RequestKey: requestKey,
			PreviousRevision: change.Revision, Revision: receipt.Revision, Policy: change.Policy,
		})
	})
}
