package backend

import (
	"context"
	"database/sql"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"

	"github.com/kiroeko/astra-wanderer/server/platform/services/storage"
)

const (
	scopedStoragePermission = "storage.moderate"
	storageGrantsPermission = "storage.grants"
)

type operatorStorageReader interface {
	rowQuery
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type operatorStorageRights struct {
	access staff.Access
	scopes map[string]struct{}
}

func (r operatorStorageRights) has(permission string) bool {
	return slices.Contains(r.access.Permissions, permission)
}

func (r operatorStorageRights) canOpen() bool {
	return r.has("storage.read") || len(r.scopes) != 0
}

func (r operatorStorageRights) canRead(collection string) bool {
	return r.has("storage.read") || r.hasScope(collection)
}

func (r operatorStorageRights) canReadSystem() bool {
	return r.access.Role == Admin && r.has("storage.read")
}

func (r operatorStorageRights) canReadOwner(collection, owner string) bool {
	return r.canRead(collection) && (owner != SystemStorageOwner || r.canReadSystem())
}

func (r operatorStorageRights) canUpdate(collection string) bool {
	return r.has("storage.write") || r.hasScope(collection)
}

func (r operatorStorageRights) hasScope(collection string) bool {
	_, found := r.scopes[collection]
	return found
}

func (r operatorStorageRights) canCreate() bool { return r.has("storage.write") }

func (r operatorStorageRights) canDelete() bool { return r.has("storage.delete") }

func (r operatorStorageRights) canWrite(write StorageWriteRequest) bool {
	return r.has("storage.write") || r.canWriteWithinScope(write)
}

func (r operatorStorageRights) canWriteWithinScope(write StorageWriteRequest) bool {
	return r.hasScope(write.Collection.Key) && write.Owner != SystemStorageOwner && write.Revision != "" && write.Policy == nil
}

func (r operatorStorageRights) canImportGlobally() bool {
	return r.has(storageImportPermission) && r.has("storage.write")
}

func (r operatorStorageRights) canImport() bool {
	return r.canImportGlobally() || len(r.scopes) != 0
}

func (r operatorStorageRights) canImportTarget(collection, owner string) bool {
	return r.canImportGlobally() || owner != SystemStorageOwner && r.hasScope(collection)
}

func (r operatorStorageRights) canImportWrite(write StorageWriteRequest) bool {
	return r.canImportGlobally() || r.canWriteWithinScope(write)
}

func operatorStorageAccess(ctx context.Context, db operatorStorageReader, actor Identity) (operatorStorageRights, error) {
	if actor.Scope != "operator" {
		return operatorStorageRights{}, ErrForbidden
	}
	access, err := staff.ResolveAccess(ctx, db, actor)
	if err != nil {
		return operatorStorageRights{}, err
	}
	rights := operatorStorageRights{access: access}
	if !rights.has(scopedStoragePermission) {
		return rights, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT collection_key FROM operator_storage_collection_grants WHERE actor_id = $1`, actor.ID)
	if err != nil {
		return operatorStorageRights{}, err
	}
	defer rows.Close()
	rights.scopes = make(map[string]struct{})
	for rows.Next() {
		var collection string
		if err := rows.Scan(&collection); err != nil {
			return operatorStorageRights{}, err
		}
		rights.scopes[collection] = struct{}{}
	}
	return rights, rows.Err()
}

// Callers must already hold the actor's account lock as part of their ordered
// account set. Grant changes use the same lock, and ACL templates are locked
// against permission edits until this transaction has finished.
func (s *Store) lockOperatorStorageAccess(ctx context.Context, tx *sql.Tx, actor Identity, access [32]byte) (operatorStorageRights, error) {
	var template string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(operator_acl_key, '') FROM accounts WHERE id = $1`, actor.ID).Scan(&template); err != nil {
		return operatorStorageRights{}, err
	}
	if template != "" {
		if err := tx.QueryRowContext(ctx, `SELECT template_key FROM operator_acl_templates WHERE template_key = $1 FOR SHARE`, template).Scan(&template); err != nil {
			return operatorStorageRights{}, err
		}
	}
	if err := lockAccessSession(ctx, tx, actor, access); err != nil {
		return operatorStorageRights{}, err
	}
	return operatorStorageAccess(ctx, tx, actor)
}

type storageGrantReceipt struct {
	Collection string `json:"collection"`
	Granted    bool   `json:"granted"`
	Changed    bool   `json:"changed"`
}

func (a *API) registerOperatorStorageGrants() {
	const path = "/v1/admin/storage/grants/{account}"
	a.operator("GET "+path, storageGrantsPermission, a.operatorStorageGrants)
	a.operator("PUT "+path+"/{collection}", storageGrantsPermission, func(w http.ResponseWriter, r *http.Request, actor Identity) error {
		return a.changeOperatorStorageGrant(w, r, actor, true)
	})
	a.operator("DELETE "+path+"/{collection}", storageGrantsPermission, func(w http.ResponseWriter, r *http.Request, actor Identity) error {
		return a.changeOperatorStorageGrant(w, r, actor, false)
	})
}

func (a *API) operatorStorageGrants(w http.ResponseWriter, r *http.Request, _ Identity) error {
	account := r.PathValue("account")
	if !ValidKey(account, 64) || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	var result struct {
		Collections []string `json:"collections"`
	}
	err := a.store.db.QueryRowContext(r.Context(), `SELECT ARRAY(SELECT collection_key::text FROM operator_storage_collection_grants
		WHERE actor_id = a.id ORDER BY collection_key) FROM accounts a WHERE a.id = $1 AND a.deletion_requested_at IS NULL`, account).
		Scan(&result.Collections)
	if IsMissing(err) {
		return ErrNotFound
	}
	if result.Collections == nil {
		result.Collections = []string{}
	}
	return Respond(w, result, err)
}

func (a *API) changeOperatorStorageGrant(w http.ResponseWriter, r *http.Request, actor Identity, granting bool) error {
	account, collection := r.PathValue("account"), r.PathValue("collection")
	if !ValidKey(account, 64) || !ValidKey(collection, 48) || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	if _, known := a.collections[collection]; granting && !known {
		return ErrNotFound
	}
	var input struct {
		Reason string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	access, err := requestBearerHash(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	guard := func(tx *sql.Tx) error {
		if granting {
			if err := storage.LockScopeTx(ctx, tx, collection, false); err != nil {
				return err
			}
		}
		if err := canManageAccount(ctx, tx, actor, account); err != nil {
			return err
		}
		rights, err := a.store.lockOperatorStorageAccess(ctx, tx, actor, access)
		if err != nil {
			return err
		}
		if !rights.has(storageGrantsPermission) {
			return ErrForbidden
		}
		return nil
	}
	action := "revoke_storage_collection"
	if granting {
		action = "grant_storage_collection"
	}
	receipt, err := recordOperatorChange(ctx, a.store, actor, storageGrantsPermission, r.Header.Get("Idempotency-Key"), action, account,
		input.Reason, struct {
			Collection string `json:"collection"`
		}{collection}, func(tx *sql.Tx) (storageGrantReceipt, error) {
			var result sql.Result
			var err error
			if granting {
				var role Role
				if err := tx.QueryRowContext(ctx, `SELECT role FROM accounts WHERE id = $1`, account).Scan(&role); err != nil {
					return storageGrantReceipt{}, err
				}
				if roleLevel(role) < roleLevel(Moderator) {
					return storageGrantReceipt{}, ErrForbidden
				}
				result, err = tx.ExecContext(ctx, `INSERT INTO operator_storage_collection_grants (actor_id, collection_key)
					VALUES ($1, $2) ON CONFLICT DO NOTHING`, account, collection)
			} else {
				result, err = tx.ExecContext(ctx, `DELETE FROM operator_storage_collection_grants WHERE actor_id = $1 AND collection_key = $2`, account, collection)
			}
			if err != nil {
				return storageGrantReceipt{}, err
			}
			changed, err := result.RowsAffected()
			return storageGrantReceipt{Collection: collection, Granted: granting, Changed: changed != 0}, err
		}, guard)
	return Respond(w, receipt, err)
}
