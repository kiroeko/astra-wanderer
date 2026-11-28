package game

import (
	"context"
	"os"
	"strings"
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

func TestMySQLCheckGameSchemaChecksDropColumns(t *testing.T) {
	store := testStore(t)
	store.DB().SetMaxOpenConns(1)
	if _, err := store.DB().ExecContext(t.Context(), "CREATE TEMPORARY TABLE exploration_drops (id INT, room_id INT)"); err != nil {
		t.Fatal(err)
	}
	if err := CheckSchema(t.Context(), store); err == nil || !strings.Contains(err.Error(), "map_key") {
		t.Fatalf("expected a schema error identifying the missing column, got %v", err)
	}
	if err := store.CheckSchema(t.Context()); err != nil {
		t.Fatalf("platform schema checks depend on the game's drops: %v", err)
	}
}
