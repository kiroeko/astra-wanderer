package game

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

func testStore(t *testing.T) *backend.Store {
	t.Helper()
	dsn := os.Getenv("ASTRA_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("use server/scripts/test_mysql.py for an isolated MySQL instance")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	store, err := backend.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	return store
}
