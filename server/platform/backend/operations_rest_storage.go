package backend

import (
	"encoding/json"

	storagehttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/storage"
)

type StorageScopeHookInput = storagehttp.StorageScopeHookInput
type StorageListHookInput = storagehttp.StorageListHookInput
type StorageIndexHookQuery = storagehttp.StorageIndexHookQuery
type StorageIndexHookResults = storagehttp.StorageIndexHookResults
type StorageIndexHookInput = storagehttp.StorageIndexHookInput
type StorageWriteHookInput = storagehttp.StorageWriteHookInput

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
