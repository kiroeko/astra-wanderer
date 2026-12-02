//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/hostlifecycle"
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
	root := t.TempDir()
	host := map[string]any{
		"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "role": "matchmaker", "cluster": true,
		"cluster_key": rand.Text() + rand.Text(), "drain": "0s",
		"effect_journal_directory": filepath.Join(root, "effects"),
	}
	if dll := os.Getenv("ASTRA_NATIVE_DLL"); dll != "" {
		host["dll"] = dll
	}
	settings, err := json.Marshal(map[string]any{"format_version": 1, "database": map[string]string{"dsn": dsn}, "host": host})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "settings.json")
	if err := os.WriteFile(path, settings, 0600); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if _, err := store.DB().ExecContext(ctx, `CREATE TABLE player_saves (previous_data text NOT NULL);
		INSERT INTO player_saves VALUES ('unchanged')`); err != nil {
		t.Fatal(err)
	}
	if err := serve(ctx, []string{"-config", path}, logger, hostlifecycle.Hooks{}); err == nil || !strings.Contains(err.Error(), "select an empty Astra database") {
		t.Fatalf("startup did not reject older tables: %v", err)
	}
	var data string
	var versionTableCreated bool
	if err := store.DB().QueryRowContext(ctx, `SELECT previous_data,to_regclass('goose_db_version') IS NOT NULL FROM player_saves`).
		Scan(&data, &versionTableCreated); err != nil || data != "unchanged" || versionTableCreated {
		t.Fatalf("rejected startup wrote to the old database: %q, version table %t (%v)", data, versionTableCreated, err)
	}
	if _, err := store.DB().ExecContext(ctx, "DROP TABLE player_saves"); err != nil {
		t.Fatal(err)
	}

	stop, cancel := context.WithTimeout(ctx, 22*time.Second)
	defer cancel()
	type startingHost struct {
		ready chan readyHostLog
		done  chan struct{}
		err   error
	}
	var hosts []*startingHost
	for i := range 2 {
		host := &startingHost{ready: make(chan readyHostLog, 1), done: make(chan struct{})}
		hosts = append(hosts, host)
		args := []string{"-config", path, "-node", "schema-" + rand.Text()}
		if i == 0 && os.Getenv("ASTRA_NATIVE_DLL") != "" {
			args = append(args, "-role", "combined")
		}
		go func() {
			defer close(host.done)
			host.err = serve(stop, args, slog.New(slog.NewJSONHandler(readyHostWriter{host.ready}, nil)), hostlifecycle.Hooks{})
		}()
		t.Cleanup(func() {
			select {
			case <-host.done:
				if host.err != nil {
					t.Errorf("stop host: %v", host.err)
				}
			case <-time.After(8 * time.Second):
				t.Error("host did not stop")
			}
		})
	}
	for _, host := range hosts {
		select {
		case live := <-host.ready:
			client := &http.Client{Timeout: 2 * time.Second}
			response, err := shutdownHostRequest(stop, client, http.MethodGet, live.HTTP+"/readyz", "", "")
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			client.CloseIdleConnections()
			if response.StatusCode != http.StatusOK {
				t.Fatalf("first start returned readiness %d", response.StatusCode)
			}
		case <-host.done:
			t.Fatalf("host did not initialize the empty database: %v", host.err)
		case <-stop.Done():
			t.Fatal(stop.Err())
		}
	}
	var versionCount int
	if err := store.DB().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM goose_db_version WHERE version_id=1)
		+ (SELECT count(*) FROM game_schema_version WHERE version_id=1)`).Scan(&versionCount); err != nil || versionCount != 2 {
		t.Fatalf("v1 schema must be installed once: %d records (%v)", versionCount, err)
	}
	if err := store.CheckSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := game.CheckSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
}
