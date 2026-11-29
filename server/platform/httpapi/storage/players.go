// Package storage mounts collection object and index routes.
package storage

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	domain "github.com/kiroeko/astra-wanderer/server/platform/services/storage"
)

type PlayerOperations struct {
	List        httpapi.GameOperation[StorageListHookInput, domain.StoragePage]
	Read        httpapi.GameOperation[domain.StorageObjectRef, domain.StorageObject]
	Write       httpapi.GameOperation[StorageWriteHookInput, domain.StorageObject]
	Delete      httpapi.GameChange[domain.StorageDeleteRequest]
	Query       httpapi.GameOperation[StorageIndexHookInput, domain.Results]
	ReadBatch   httpapi.GameOperation[domain.StorageBatch[domain.StorageObjectRef], domain.StorageBatch[domain.StorageObject]]
	WriteBatch  httpapi.GameOperation[domain.StorageBatch[StorageWriteHookInput], domain.StorageBatch[domain.StorageObject]]
	DeleteBatch httpapi.GameChange[domain.StorageBatch[domain.StorageDeleteRequest]]
}

type playerEndpoints struct {
	store       *domain.Repository
	collections map[string]domain.StorageCollection
	ops         PlayerOperations
}

func RegisterPlayer(player httpapi.Player, store *domain.Repository, collections map[string]domain.StorageCollection, ops PlayerOperations) error {
	if player == nil || store == nil || collections == nil {
		return errors.New("storage requires player authentication, a repository and a collection catalog")
	}
	a := playerEndpoints{store: store, collections: collections, ops: ops}
	a.register(player)
	return nil
}

type PageHookInput = httpapi.PageInput

type StorageScopeHookInput struct {
	Collection string `json:"collection"`
	Owner      string `json:"owner_id"`
}

type StorageListHookInput struct {
	StorageScopeHookInput
	PageHookInput
}

type StorageIndexHookQuery = domain.Query
type StorageIndexHookResults = domain.Results

type StorageIndexHookInput struct {
	StorageScopeHookInput
	Query StorageIndexHookQuery `json:"query"`
}

type StorageWriteHookInput struct {
	domain.StorageObjectRef
	Revision string          `json:"revision"`
	Value    json.RawMessage `json:"value"`
}

func validStorageHookWrites(original, projected []StorageWriteHookInput) bool {
	if len(original) != len(projected) {
		return false
	}
	for i, item := range original {
		if item.StorageObjectRef != projected[i].StorageObjectRef || item.Revision != projected[i].Revision {
			return false
		}
	}
	return true
}

type storageWrite struct {
	Revision string          `json:"revision"`
	Value    json.RawMessage `json:"value"`
}

func (a playerEndpoints) register(player httpapi.Player) {
	player("POST /v1/storage/{collection}/query", a.queryStorage)
	player("POST /v1/storage/batch/read", a.readStorageBatch)
	player("POST /v1/storage/batch/write", a.writeStorageBatch)
	player("POST /v1/storage/batch/delete", a.deleteStorageBatch)
	player("GET /v1/storage/{collection}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		collection, owner, err := a.storageScope(r, user)
		if err != nil {
			return err
		}
		query := r.URL.Query()
		after := query.Get("after")
		if after != "" && !keys.Valid(after, 64) {
			return domain.ErrInvalid
		}
		limit := 32
		if count := query.Get("limit"); count != "" {
			limit, err = strconv.Atoi(count)
			if err != nil || limit < 1 || limit > 64 {
				return domain.ErrInvalid
			}
		}
		scope := StorageScopeHookInput{Collection: collection.Key, Owner: owner}
		input := StorageListHookInput{StorageScopeHookInput: scope, PageHookInput: PageHookInput{Cursor: after, Limit: limit}}
		page, err := a.ops.List.Invoke(r.Context(), user, input,
			func(ctx context.Context, projected StorageListHookInput) (domain.StoragePage, error) {
				if projected.StorageScopeHookInput != scope || projected.Limit < 1 || projected.Limit > 64 ||
					projected.Cursor != "" && !keys.Valid(projected.Cursor, 64) {
					return domain.StoragePage{}, domain.ErrInvalid
				}
				return a.store.ListObjects(ctx, scope.Collection, scope.Owner, projected.Cursor, user.ID, projected.Limit)
			})
		return httpjson.OK(w, page, err)
	})
	player("GET /v1/storage/{collection}/{key}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		collection, owner, err := a.storageScope(r, user)
		if err != nil {
			return err
		}
		target := domain.StorageObjectRef{Collection: collection.Key, Owner: owner, Key: r.PathValue("key")}
		object, err := a.ops.Read.Invoke(r.Context(), user, target,
			func(ctx context.Context, projected domain.StorageObjectRef) (domain.StorageObject, error) {
				if projected != target {
					return domain.StorageObject{}, domain.ErrInvalid
				}
				return a.store.ReadObject(ctx, target.Collection, target.Owner, target.Key, user.ID)
			})
		return httpjson.OK(w, object, err)
	})
	player("PUT /v1/storage/{collection}/{key}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		collection, err := a.writableStorage(r, user)
		if err != nil {
			return err
		}
		var input storageWrite
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		target := domain.StorageObjectRef{Collection: collection.Key, Owner: user.ID, Key: r.PathValue("key")}
		operation := StorageWriteHookInput{StorageObjectRef: target, Revision: input.Revision, Value: input.Value}
		object, err := a.ops.Write.Invoke(r.Context(), user, operation,
			func(ctx context.Context, projected StorageWriteHookInput) (domain.StorageObject, error) {
				if projected.StorageObjectRef != target || projected.Revision != input.Revision {
					return domain.StorageObject{}, domain.ErrInvalid
				}
				objects, err := a.store.PutPlayerObjects(ctx, []domain.StorageWriteRequest{{
					Collection: collection, Owner: user.ID, Key: target.Key, Revision: input.Revision, Value: projected.Value,
				}})
				if err != nil {
					return domain.StorageObject{}, err
				}
				return objects[0], nil
			})
		return httpjson.OK(w, object, err)
	})
	player("DELETE /v1/storage/{collection}/{key}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		collection, err := a.writableStorage(r, user)
		if err != nil {
			return err
		}
		input := domain.StorageDeleteRequest{
			StorageObjectRef: domain.StorageObjectRef{Collection: collection.Key, Owner: user.ID, Key: r.PathValue("key")},
			Revision:         r.URL.Query().Get("revision"),
		}
		err = a.ops.Delete.Invoke(r.Context(), user, input, func(ctx context.Context, projected domain.StorageDeleteRequest) error {
			if projected != input {
				return domain.ErrInvalid
			}
			return a.store.DeletePlayerObjects(ctx, []domain.StorageDeleteRequest{input})
		})
		return httpjson.NoContent(w, err)
	})
}

func (a playerEndpoints) storageScope(r *http.Request, user identity.Identity) (domain.StorageCollection, string, error) {
	return a.storageAccess(user, domain.StorageObjectRef{
		Collection: r.PathValue("collection"), Owner: r.URL.Query().Get("owner_id"), Key: r.PathValue("key"),
	}, r.Method == http.MethodPost)
}

func (a playerEndpoints) storageAccess(user identity.Identity, ref domain.StorageObjectRef, allowWildcard bool) (domain.StorageCollection, string, error) {
	collection, ok := a.collections[ref.Collection]
	if !ok {
		return domain.StorageCollection{}, "", domain.ErrNotFound
	}
	if ref.Key != "" && !keys.Valid(ref.Key, 64) {
		return domain.StorageCollection{}, "", domain.ErrInvalid
	}
	owner := ref.Owner
	if owner == "" {
		owner = user.ID
	}
	if owner == "*" && allowWildcard && collection.PublicRead {
		return collection, owner, nil
	}
	if owner == "*" && allowWildcard {
		return domain.StorageCollection{}, "", domain.ErrForbidden
	}
	if !keys.Valid(owner, 64) {
		return domain.StorageCollection{}, "", domain.ErrInvalid
	}
	if owner != user.ID && !collection.PublicRead {
		return domain.StorageCollection{}, "", domain.ErrForbidden
	}
	return collection, owner, nil
}

func (a playerEndpoints) writableStorage(r *http.Request, user identity.Identity) (domain.StorageCollection, error) {
	return a.writableStorageRef(user, domain.StorageObjectRef{
		Collection: r.PathValue("collection"), Owner: r.URL.Query().Get("owner_id"), Key: r.PathValue("key"),
	})
}

func (a playerEndpoints) writableStorageRef(user identity.Identity, ref domain.StorageObjectRef) (domain.StorageCollection, error) {
	collection, owner, err := a.storageAccess(user, ref, false)
	if err == nil && (owner != user.ID || !collection.ClientWritable) {
		err = domain.ErrForbidden
	}
	return collection, err
}
func (a playerEndpoints) readStorageBatch(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	var input domain.StorageBatch[domain.StorageObjectRef]
	if err := httpjson.Read(w, r, &input); err != nil {
		return err
	}
	page, err := a.ops.ReadBatch.Invoke(r.Context(), user, input,
		func(ctx context.Context, projected domain.StorageBatch[domain.StorageObjectRef]) (domain.StorageBatch[domain.StorageObject], error) {
			for i, ref := range projected.Objects {
				_, owner, err := a.storageAccess(user, ref, false)
				if err != nil {
					return domain.StorageBatch[domain.StorageObject]{}, err
				}
				projected.Objects[i].Owner = owner
			}
			objects, err := a.store.ReadVisibleObjects(ctx, projected.Objects, user.ID)
			return domain.StorageBatch[domain.StorageObject]{Objects: objects}, err
		})
	return httpjson.OK(w, page, err)
}

func (a playerEndpoints) writeStorageBatch(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	var input domain.StorageBatch[StorageWriteHookInput]
	if err := httpjson.Read(w, r, &input); err != nil {
		return err
	}
	page, err := a.ops.WriteBatch.Invoke(r.Context(), user, input,
		func(ctx context.Context, projected domain.StorageBatch[StorageWriteHookInput]) (domain.StorageBatch[domain.StorageObject], error) {
			if !validStorageHookWrites(input.Objects, projected.Objects) {
				return domain.StorageBatch[domain.StorageObject]{}, domain.ErrInvalid
			}
			writes := make([]domain.StorageWriteRequest, 0, len(projected.Objects))
			for _, item := range projected.Objects {
				collection, err := a.writableStorageRef(user, item.StorageObjectRef)
				if err != nil {
					return domain.StorageBatch[domain.StorageObject]{}, err
				}
				writes = append(writes, domain.StorageWriteRequest{Collection: collection, Owner: user.ID, Key: item.Key,
					Revision: item.Revision, Value: item.Value})
			}
			objects, err := a.store.PutPlayerObjects(ctx, writes)
			return domain.StorageBatch[domain.StorageObject]{Objects: objects}, err
		})
	return httpjson.OK(w, page, err)
}

func (a playerEndpoints) deleteStorageBatch(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	var input domain.StorageBatch[domain.StorageDeleteRequest]
	if err := httpjson.Read(w, r, &input); err != nil {
		return err
	}
	err := a.ops.DeleteBatch.Invoke(r.Context(), user, input,
		func(ctx context.Context, projected domain.StorageBatch[domain.StorageDeleteRequest]) error {
			if !slices.Equal(input.Objects, projected.Objects) {
				return domain.ErrInvalid
			}
			for i, item := range projected.Objects {
				if _, err := a.writableStorageRef(user, item.StorageObjectRef); err != nil {
					return err
				}
				projected.Objects[i].Owner = user.ID
			}
			return a.store.DeletePlayerObjects(ctx, projected.Objects)
		})
	return httpjson.NoContent(w, err)
}
func (a playerEndpoints) queryStorage(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	collection, owner, err := a.storageScope(r, user)
	if err != nil {
		return err
	}
	var query domain.Query
	if err := httpjson.Read(w, r, &query); err != nil {
		return err
	}
	scope := domain.IndexScope{Collection: collection.Key, Owner: owner, Actor: user.ID, Viewer: user.ID}
	hookScope := StorageScopeHookInput{Collection: collection.Key, Owner: owner}
	page, err := a.ops.Query.Invoke(r.Context(), user, StorageIndexHookInput{hookScope, query},
		func(ctx context.Context, input StorageIndexHookInput) (StorageIndexHookResults, error) {
			if input.StorageScopeHookInput != hookScope || !sameStorageQueryFields(query, input.Query) {
				return domain.Results{}, domain.ErrInvalid
			}
			read, cancel := context.WithTimeout(ctx, domain.IndexQueryTimeout)
			defer cancel()
			return a.store.QueryIndex(read, scope, collection.Indexes, input.Query)
		})
	return httpjson.OK(w, page, err)
}

func sameStorageQueryFields(first, next domain.Query) bool {
	sameIndex := func(a, b domain.Condition) bool { return a.Index == b.Index }
	return first.Index == next.Index && first.After == next.After && slices.Equal(first.Order, next.Order) &&
		slices.EqualFunc(first.All, next.All, sameIndex) && slices.EqualFunc(first.Any, next.Any, sameIndex)
}
