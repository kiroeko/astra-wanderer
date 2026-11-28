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
	path := writeServeConfig(t, `{"format_version":1}`)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for range 2 {
		if err := run([]string{"migrate", "-config", path}, logger); err != nil {
			t.Fatalf("migrate command: %v", err)
		}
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
	var ids []string
	for range 2 {
		email := strings.ToLower(rand.Text()) + "@example.test"
		password := rand.Text()
		t.Setenv("ASTRA_ADMIN_PASSWORD", password)
		if err := run([]string{"provision-admin", "-config", path, "-email", email, "-name", "Developer fixture"}, logger); err != nil {
			t.Fatalf("provision-admin command: %v", err)
		}
		session, err := store.Login(t.Context(), email, password)
		if err != nil || session.Role != backend.Admin {
			t.Fatalf("unexpected provisioned role: %q %v", session.Role, err)
		}
		ids = append(ids, session.ID)
	}
	if ids[0] == ids[1] {
		t.Fatal("two provisioned administrators share an account ID")
	}
}
