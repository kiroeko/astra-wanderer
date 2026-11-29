package storage

import (
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

// DefineCollections validates the chosen definitions and owns copies of the
// index and filter data. The host registers their indexes before serving.
func DefineCollections(definitions []StorageCollection) (map[string]StorageCollection, error) {
	collections := make(map[string]StorageCollection, len(definitions))
	for _, collection := range definitions {
		if _, exists := collections[collection.Key]; exists || !keys.Valid(collection.Key, 48) {
			return nil, ErrInvalid
		}
		if err := ValidateStorageIndexes(collection.Indexes); err != nil {
			return nil, err
		}
		collection.Indexes = slices.Clone(collection.Indexes)
		for i := range collection.Indexes {
			index := &collection.Indexes[i]
			index.Filter = slices.Clone(index.Filter)
			for j := range index.Filter {
				index.Filter[j].Value = slices.Clone(index.Filter[j].Value)
			}
		}
		collections[collection.Key] = collection
	}
	return collections, nil
}
