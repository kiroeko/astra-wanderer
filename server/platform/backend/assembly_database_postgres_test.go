package backend

import (
	"context"
	"database/sql"
	"os"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/deletion"
)

func testPostgresSelectedStore(t *testing.T, environment string, selection ...schema.Component) *Store {
	t.Helper()
	dsn := os.Getenv(environment)
	if dsn == "" {
		t.Skipf("set %s to a dedicated empty PostgreSQL database", environment)
	}
	ctx := t.Context()
	store, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	db := store.DB()
	var tables int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_catalog.pg_tables WHERE schemaname = current_schema()`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("assembly fixture must be empty: %d tables (%v)", tables, err)
	}
	for range 2 {
		if err := schema.Install(ctx, db, selection...); err != nil {
			t.Fatal(err)
		}
	}
	if err := schema.CheckSelection(ctx, db, selection...); err != nil {
		t.Fatal(err)
	}
	return store
}

func retireTestAccount(t *testing.T, ctx context.Context, fixture *Store, service *deletion.Service, account string) {
	t.Helper()
	_, receipt := credentials.NewToken()
	_, err := InTx(ctx, fixture, func(tx *sql.Tx) (deletion.Status, error) {
		if err := identity.LockAccountForUpdate(ctx, tx, account); err != nil {
			return deletion.Status{}, err
		}
		return service.EnqueueTx(ctx, tx, account, receipt)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ProcessNext(ctx); err != nil {
		t.Fatal(err)
	}
	status, err := service.ByReceipt(ctx, receipt)
	if err != nil || status.State != "complete" {
		t.Fatalf("account retirement did not complete: %+v, %v", status, err)
	}
}

func retireTestCharacters(ctx context.Context, tx *sql.Tx, account string, dependents func(context.Context, *sql.Tx, []string) error) error {
	ids, err := characters.LockOwnedIDs(ctx, tx, account)
	if err != nil {
		return err
	}
	if dependents != nil {
		if err := dependents(ctx, tx, ids); err != nil {
			return err
		}
	}
	if err := characters.RecordDeletedIDs(ctx, tx, ids); err != nil {
		return err
	}
	return characters.DeleteOwned(ctx, tx, account)
}

func retireTestAssets(ctx context.Context, tx *sql.Tx, ids []string) error {
	if err := assets.DeleteBalancesInTx(ctx, tx, ids); err != nil {
		return err
	}
	return assets.DeleteHistoryInTx(ctx, tx, ids)
}
