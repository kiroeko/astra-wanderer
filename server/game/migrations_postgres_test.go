package game

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

func TestPostgresCheckGameSchemaChecksDropColumns(t *testing.T) {
	dsn := os.Getenv("ASTRA_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set ASTRA_TEST_POSTGRES_DSN to use a disposable PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	provision, err := backend.OpenPostgreSQL(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer provision.Close()
	if err := provision.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, provision); err != nil {
		t.Fatal(err)
	}

	// A fresh pool has no cached schema probes. Its temporary replacement
	// exercises a missing deployment column without changing real tables.
	game, err := backend.OpenPostgreSQL(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer game.Close()
	game.DB().SetMaxOpenConns(1)
	if _, err := game.DB().ExecContext(ctx, "CREATE TEMPORARY TABLE exploration_drops (id integer, room_id integer)"); err != nil {
		t.Fatal(err)
	}
	if err := CheckSchema(ctx, game); err == nil || !strings.Contains(err.Error(), "map_key") {
		t.Fatalf("expected a schema error identifying the missing column, got %v", err)
	}
	if err := game.CheckSchema(ctx); err != nil {
		t.Fatalf("platform schema checks depend on the game's drops: %v", err)
	}
}
