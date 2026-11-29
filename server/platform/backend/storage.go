package backend

import storagehttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/storage"

func (a *API) registerStorageRoutes() error {
	return storagehttp.RegisterPlayer(a.Protect, &a.store.Repository, a.collections, storagehttp.PlayerOperations{
		List:        bindGameOperation[StorageListHookInput, StoragePage](a, "storage.list"),
		Read:        bindGameOperation[StorageObjectRef, StorageObject](a, "storage.read"),
		Write:       bindGameOperation[StorageWriteHookInput, StorageObject](a, "storage.write"),
		Delete:      bindGameChange[StorageDeleteRequest](a, "storage.delete"),
		Query:       bindGameOperation[StorageIndexHookInput, StorageIndexHookResults](a, "storage.query"),
		ReadBatch:   bindGameOperation[StorageBatch[StorageObjectRef], StorageBatch[StorageObject]](a, "storage.batch_read"),
		WriteBatch:  bindGameOperation[StorageBatch[StorageWriteHookInput], StorageBatch[StorageObject]](a, "storage.batch_write"),
		DeleteBatch: bindGameChange[StorageBatch[StorageDeleteRequest]](a, "storage.batch_delete"),
	})
}
