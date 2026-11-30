//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

func TestPostgresFullAssemblyFromEmptyDatabase(t *testing.T) {
	dsn := os.Getenv("ASTRA_FULL_SCHEMA_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set ASTRA_FULL_SCHEMA_TEST_POSTGRES_DSN to an empty PostgreSQL database")
	}
	ctx := t.Context()
	store, err := backend.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var preexisting int
	if err := store.DB().QueryRowContext(ctx,
		`SELECT count(*) FROM pg_catalog.pg_tables WHERE schemaname = current_schema()`).Scan(&preexisting); err != nil || preexisting != 0 {
		t.Fatalf("full-install fixture must be empty: %d tables (%v)", preexisting, err)
	}
	settings, err := json.Marshal(map[string]any{"format_version": 1, "database": map[string]string{"dsn": dsn}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, settings, 0600); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for range 2 {
		if err := run([]string{"migrate", "-config", path}, logger); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.CheckSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := game.CheckSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
}
