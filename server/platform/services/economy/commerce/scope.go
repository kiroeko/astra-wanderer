package commerce

import (
	"context"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

// BindScopeTx prevents a provider key from being reused for a different merchant.
func BindScopeTx(ctx context.Context, tx *sql.Tx, provider, scope string) error {
	var owner string
	err := tx.QueryRowContext(ctx, `INSERT INTO platform_commerce_scopes(provider_key,commerce_scope)
		VALUES($1,$2) ON CONFLICT (provider_key) DO UPDATE SET commerce_scope = EXCLUDED.commerce_scope
		WHERE platform_commerce_scopes.commerce_scope = EXCLUDED.commerce_scope RETURNING commerce_scope`, provider, scope).Scan(&owner)
	if postgres.IsMissing(err) {
		return errors.New("platform merchant scope does not match this database")
	}
	return err
}
