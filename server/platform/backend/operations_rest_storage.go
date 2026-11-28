package backend

import (
	"encoding/json"
)

type StorageScopeHookInput struct {
	Collection string `json:"collection"`
	Owner      string `json:"owner_id"`
}

type StorageListHookInput struct {
	StorageScopeHookInput
	PageHookInput
}

type StorageIndexHookQuery = storageQuery
type StorageIndexHookResults = storageResults

type StorageIndexHookInput struct {
	StorageScopeHookInput
	Query StorageIndexHookQuery `json:"query"`
}

type StorageWriteHookInput struct {
	StorageObjectRef
	Revision string          `json:"revision"`
	Value    json.RawMessage `json:"value"`
}

type SaveSlotHookInput struct {
	Slot int `json:"slot"`
}

type SaveSlotWriteHookInput struct {
	SaveSlotHookInput
	Revision string          `json:"revision"`
	Value    json.RawMessage `json:"value"`
}

type SaveSlotDeleteHookInput struct {
	SaveSlotHookInput
	Revision string `json:"revision"`
}

func storageRESTOperations() []Operation {
	return []Operation{
		restOperation[StorageListHookInput, StoragePage]("storage.list"),
		restOperation[StorageIndexHookInput, StorageIndexHookResults]("storage.query"),
		restOperation[StorageObjectRef, StorageObject]("storage.read"),
		restOperation[StorageWriteHookInput, StorageObject]("storage.write"),
		restOperation[StorageDeleteRequest, EmptyOperationInput]("storage.delete"),
		restOperation[StorageBatch[StorageObjectRef], StorageBatch[StorageObject]]("storage.batch_read"),
		restOperation[StorageBatch[StorageWriteHookInput], StorageBatch[StorageObject]]("storage.batch_write"),
		restOperation[StorageBatch[StorageDeleteRequest], EmptyOperationInput]("storage.batch_delete"),
		restOperation[SaveSlotHookInput, SaveSlot]("save_slots.read"),
		restOperation[SaveSlotWriteHookInput, SaveSlot]("save_slots.write"),
		restOperation[SaveSlotDeleteHookInput, EmptyOperationInput]("save_slots.delete"),
	}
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
