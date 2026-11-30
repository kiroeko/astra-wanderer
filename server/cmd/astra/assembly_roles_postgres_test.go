//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/hostlifecycle"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresCompleteAssemblyByNodeRole(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("use an isolated PostgreSQL database and the built native bridge")
	}
	db, err := backend.OpenStore(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := game.Migrate(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	clusterKey := rand.Text() + rand.Text()
	for _, role := range []directory.NodeRole{directory.NodeCombined, directory.NodeMatchmaker, directory.NodeRoom} {
		t.Run(string(role), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			root := t.TempDir()
			node := "assembly-" + rand.Text()
			index := "assembly_rank_" + string(role)
			config, err := json.Marshal(map[string]any{
				"format_version": 1, "database": map[string]string{"dsn": dsn},
				"host": map[string]any{
					"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "node": node,
					"role": role, "cluster": true, "cluster_key": clusterKey, "dll": dll,
					"drain": "0s", "effect_journal_directory": filepath.Join(root, "effects"),
				},
				"storage_indexes": map[string][]backend.StorageIndex{
					"profile": {{Name: index, Path: "rank", Kind: "number"}},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "settings.json")
			if err := os.WriteFile(path, config, 0600); err != nil {
				t.Fatal(err)
			}
			ready := make(chan readyHostLog, 1)
			done := make(chan struct{})
			var exitErr error
			logger := slog.New(slog.NewJSONHandler(readyHostWriter{ready}, nil))
			go func() {
				defer close(done)
				exitErr = serve(ctx, []string{"-config", path}, logger, hostlifecycle.Hooks{})
			}()
			defer func() {
				cancel()
				select {
				case <-done:
					if exitErr != nil {
						t.Errorf("stop %s: %v", role, exitErr)
					}
				case <-time.After(8 * time.Second):
					t.Error("host did not stop")
				}
			}()
			var host readyHostLog
			select {
			case host = <-ready:
			case <-done:
				t.Fatalf("%s stopped during startup: %v", role, exitErr)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if (host.UDP != "") != role.AllowsRooms() {
				t.Fatalf("%s advertised UDP address %q", role, host.UDP)
			}
			var indexExists bool
			if err := db.DB().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM storage_index_definitions
				WHERE collection_key = 'profile' AND index_name = $1 AND value_kind = 'number')`, index).Scan(&indexExists); err != nil || !indexExists {
				t.Fatalf("%s did not prepare the profile index before serving: %v", role, err)
			}
			var leasedRole directory.NodeRole
			var endpoint string
			if err := db.DB().QueryRowContext(ctx, "SELECT role, udp_endpoint FROM room_hosts WHERE id = $1", node).Scan(&leasedRole, &endpoint); err != nil ||
				leasedRole != role || endpoint != host.UDP {
				t.Fatalf("host lease = %s/%s, want %s/%s (%v)", leasedRole, endpoint, role, host.UDP, err)
			}
			client := &http.Client{Timeout: 2 * time.Second}
			defer client.CloseIdleConnections()
			for path, status := range map[string]int{
				"/healthz": 200, "/readyz": 200,
				"/v1/rooms": 401, "/v1/scoreboards": 401, "/v1/admin/scoreboards": 401,
			} {
				response, err := shutdownHostRequest(ctx, client, http.MethodGet, host.HTTP+path, "", "")
				if err != nil {
					t.Fatalf("%s GET %s: %v", role, path, err)
				}
				response.Body.Close()
				if response.StatusCode != status {
					t.Fatalf("%s GET %s returned %d, want %d", role, path, response.StatusCode, status)
				}
			}
			cancel()
			select {
			case <-done:
			case <-time.After(8 * time.Second):
				t.Fatal("host did not stop")
			}
			var present bool
			if err := db.DB().QueryRowContext(t.Context(), "SELECT EXISTS (SELECT 1 FROM room_hosts WHERE id = $1)", node).Scan(&present); err != nil || present {
				t.Fatalf("host lease was not released: %v", err)
			}
		})
	}
}
