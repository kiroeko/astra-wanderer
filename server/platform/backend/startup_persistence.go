package backend

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/storage"
)

// PreparePersistence registers the assembled storage indexes and merchant
// scopes atomically. Call it after mounting routes and before serving.
func (a *API) PreparePersistence(ctx context.Context) error {
	if len(a.collections) == 0 && len(a.platforms) == 0 {
		return nil
	}
	_, err := InTx(ctx, a.store, func(tx *sql.Tx) (struct{}, error) {
		// Acquire shared database resources in the same order on every host.
		for _, key := range slices.Sorted(maps.Keys(a.collections)) {
			if err := storage.RegisterIndexesTx(ctx, tx, a.collections[key]); err != nil {
				return struct{}{}, fmt.Errorf("prepare storage collection %q: %w", key, err)
			}
		}
		for _, key := range slices.Sorted(maps.Keys(a.platforms)) {
			config := a.platforms[key]
			if config.PurchaseVerifier == nil && config.OrderVerifier == nil &&
				config.AgreementProvider == nil && config.Report.Provider == nil {
				continue
			}
			scope := config.CommerceScope
			if scope == "" {
				scope = key
			}
			work, cancel := context.WithTimeout(ctx, 4*time.Second)
			err := bindPlatformCommerceScopeTx(work, tx, key, scope)
			cancel()
			if err != nil {
				return struct{}{}, fmt.Errorf("prepare merchant scope for provider %q: %w", key, err)
			}
		}
		return struct{}{}, nil
	})
	return err
}

func bindPlatformCommerceScopeTx(ctx context.Context, tx *sql.Tx, provider, scope string) error {
	var owner string
	err := tx.QueryRowContext(ctx, `INSERT INTO platform_commerce_scopes(provider_key,commerce_scope)
		VALUES($1,$2) ON CONFLICT (provider_key) DO UPDATE SET commerce_scope = EXCLUDED.commerce_scope
		WHERE platform_commerce_scopes.commerce_scope = EXCLUDED.commerce_scope RETURNING commerce_scope`, provider, scope).Scan(&owner)
	if IsMissing(err) {
		return errors.New("platform merchant scope does not match this database")
	}
	return err
}
