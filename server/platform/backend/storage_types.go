package backend

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/platform/services/storage"
)

type StorageCollection = storage.StorageCollection
type StorageObject = storage.StorageObject
type StoragePage = storage.StoragePage
type StorageIndex = storage.StorageIndex
type StorageIndexFilter = storage.StorageIndexFilter
type StoragePolicy = storage.StoragePolicy
type StorageReadAccess = storage.StorageReadAccess
type StorageObjectRef = storage.StorageObjectRef
type StorageWriteRequest = storage.StorageWriteRequest
type StorageDeleteRequest = storage.StorageDeleteRequest
type StorageBatch[T any] = storage.StorageBatch[T]

type storageCondition = storage.Condition
type storageSort = storage.Sort
type storageIndexScope = storage.IndexScope
type storageQuery = storage.Query
type storageResults = storage.Results
type storageBatchTarget = storage.BatchTarget

const (
	SystemStorageOwner                = storage.SystemStorageOwner
	StorageReadCollection             = storage.StorageReadCollection
	StorageReadOwner                  = storage.StorageReadOwner
	StorageReadServer                 = storage.StorageReadServer
	storageFormat                     = storage.Format
	maxObjectsPerOwner                = storage.MaxObjectsPerOwner
	maxStorageBatch                   = storage.MaxBatch
	maxStorageIndexFilters            = storage.MaxIndexFilters
	maxStorageIndexFilterNumberDigits = storage.MaxIndexFilterNumberDigits
	storageIndexQueryTimeout          = storage.IndexQueryTimeout
)

var ErrStorageRetryExhausted = storage.ErrStorageRetryExhausted

func ValidateStorageIndexes(indexes []StorageIndex) error {
	return storage.ValidateStorageIndexes(indexes)
}

func validObjectRevision(value string) bool { return storage.ValidRevision(value) }

func (s *Store) registerStorageIndexes(ctx context.Context, collection StorageCollection) error {
	return s.Repository.RegisterIndexes(ctx, collection)
}
