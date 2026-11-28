//go:build windows && amd64

package main

import (
	"crypto/rand"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

func TestPostgresCommandProvisioning(t *testing.T) {
	dsn := os.Getenv("ASTRA_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("use server/scripts/test_postgresql.py for an isolated PostgreSQL instance")
	}
	t.Setenv("ASTRA_POSTGRES_DSN", dsn)
	password := rand.Text()
	t.Setenv("ASTRA_ADMIN_PASSWORD", password)
	path := writeServeConfig(t, `{"format_version":1}`)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for range 2 {
		if err := run([]string{"migrate", "-config", path}, logger); err != nil {
			t.Fatalf("migrate command: %v", err)
		}
	}
	email := strings.ToLower(rand.Text()) + "@example.test"
	if err := run([]string{"provision-admin", "-config", path, "-email", email, "-name", "Developer fixture"}, logger); err != nil {
		t.Fatalf("provision-admin command: %v", err)
	}
	store, err := backend.OpenPostgreSQL(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.CheckSchema(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := game.CheckSchema(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	var role backend.Role
	if err := store.DB().QueryRowContext(t.Context(), "SELECT role FROM accounts WHERE email = $1", email).Scan(&role); err != nil || role != backend.Admin {
		t.Fatalf("unexpected provisioned role: %q %v", role, err)
	}
}
