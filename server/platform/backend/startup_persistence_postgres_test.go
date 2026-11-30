package backend

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/commerce"
)

func prepareTestPersistence(t *testing.T, api *API) {
	t.Helper()
	if err := api.PreparePersistence(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresAssemblyDefersAndRollsBackPersistence(t *testing.T) {
	store := testPostgresStore(t)
	ctx := t.Context()
	suffix := rand.Text()[:12]
	first := StorageCollection{Key: "assembly-a-" + suffix, Indexes: []StorageIndex{{Name: "rank", Path: "rank", Kind: "number"}}}
	last := StorageCollection{Key: "assembly-z-" + suffix, Indexes: []StorageIndex{{Name: "rank", Path: "rank", Kind: "number"}}}
	provider := "merchant-" + suffix
	options := APIOptions{
		Templates:   []CharacterTemplate{{Key: "test", Name: "Test", Initial: []byte("{}")}},
		Collections: []StorageCollection{first, last},
		Platforms: []PlatformConfig{{Key: provider, PurchaseVerifier: purchaseOnlyVerifier{},
			Products: map[string]PlatformProduct{"sample": {Currency: "USD", Amount: 1, Gold: 1}}}},
	}
	assertPersistence := func(wantIndex bool, wantMerchant string) {
		t.Helper()
		var index, collection bool
		var merchant string
		err := store.db.QueryRowContext(ctx, `SELECT
			EXISTS (SELECT 1 FROM storage_index_definitions WHERE collection_key = $1 AND index_name = 'rank'),
			EXISTS (SELECT 1 FROM storage_index_scopes WHERE collection_key = $1),
			COALESCE((SELECT commerce_scope FROM platform_commerce_scopes WHERE provider_key = $2), '')`,
			first.Key, provider).Scan(&index, &collection, &merchant)
		if err != nil {
			t.Fatal(err)
		}
		if index != wantIndex || collection != wantIndex || merchant != wantMerchant {
			t.Fatalf("first collection state = (%t, %t), merchant = %q, want (%t, %t, %q)",
				index, collection, merchant, wantIndex, wantIndex, wantMerchant)
		}
	}
	invalid := options
	invalid.Platforms = []PlatformConfig{{Key: provider}}
	if _, err := NewAPI(store, &Rooms{}, invalid); !errors.Is(err, ErrInvalid) {
		t.Fatalf("assembly accepted a provider without capabilities: %v", err)
	}
	assertPersistence(false, "")

	api, err := NewAPI(store, &Rooms{}, options)
	if err != nil {
		t.Fatal(err)
	}
	assertPersistence(false, "")

	committed := StorageCollection{Key: last.Key, Indexes: []StorageIndex{{Name: "rank", Path: "old_rank", Kind: "number"}}}
	if err := store.RegisterIndexes(ctx, committed); err != nil {
		t.Fatal(err)
	}
	if err := api.PreparePersistence(ctx); !errors.Is(err, ErrConflict) {
		t.Fatalf("preparation accepted a conflicting collection index: %v", err)
	}
	assertPersistence(false, "")

	const originalScope = "existing-shop"
	if _, err := InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, commerce.BindScopeTx(ctx, tx, provider, originalScope)
	}); err != nil {
		t.Fatal(err)
	}
	options.Collections[1] = committed
	api, err = NewAPI(store, &Rooms{}, options)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.PreparePersistence(ctx); err == nil || !strings.Contains(err.Error(), "merchant scope") {
		t.Fatalf("preparation accepted a conflicting merchant scope: %v", err)
	}
	assertPersistence(false, originalScope)

	options.Platforms[0].CommerceScope = originalScope
	api, err = NewAPI(store, &Rooms{}, options)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		prepareTestPersistence(t, api)
		assertPersistence(true, originalScope)
	}
}
