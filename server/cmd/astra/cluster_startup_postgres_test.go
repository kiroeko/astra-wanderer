//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/hostlifecycle"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/storage"
)

func TestPostgresClusterPublishesOnlyPreparedHosts(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("use an isolated PostgreSQL database and the built native bridge")
	}
	observer, err := backend.OpenStore(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close()
	if err := observer.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := game.Migrate(t.Context(), observer); err != nil {
		t.Fatal(err)
	}
	owner, err := observer.CreateAccount(t.Context(), identity.PasswordRegistration{Username: rand.Text(), DisplayName: "Placement owner", Password: rand.Text()}, backend.Player)
	if err != nil {
		t.Fatal(err)
	}
	for _, trial := range []struct {
		name    string
		role    directory.NodeRole
		invalid bool
	}{{"room_after_slow_preparation", directory.NodeRoom, false}, {"combined_on_preparation_conflict", directory.NodeCombined, true}} {
		t.Run(trial.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			defer cancel()
			root := t.TempDir()
			node, clusterKey := "startup-"+rand.Text(), rand.Text()+rand.Text()
			index := backend.StorageIndex{Name: "startup-rank-" + rand.Text(), Path: "rank", Kind: "number"}
			seed := backend.StorageCollection{Key: "profile"}
			if trial.invalid {
				committed := index
				committed.Path = "old_rank"
				seed.Indexes = []backend.StorageIndex{committed}
			}
			if err := observer.RegisterIndexes(ctx, seed); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "host.json")
			data, err := json.Marshal(map[string]any{
				"format_version": 1, "database": map[string]string{"dsn": dsn},
				"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "node": node,
					"role": trial.role, "cluster": true, "cluster_key": clusterKey, "dll": dll, "drain": "0s",
					"effect_journal_directory": filepath.Join(root, "effects")},
				"storage_indexes": map[string][]backend.StorageIndex{"profile": {index}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			args := []string{"-config", path}
			settings, err := loadServeSettings(args)
			if err != nil {
				t.Fatal(err)
			}

			entry, err := backend.NewRooms(nil, directory.Node{ID: "entry-" + rand.Text(), Role: directory.NodeMatchmaker,
				API: "http://127.0.0.1:8081"}, settings.catalog.Definitions())
			if err != nil {
				t.Fatal(err)
			}
			var sawCandidate, allowCandidate bool
			if err := entry.ConfigureCluster(ctx, observer, clusterKey, backend.HostClusterOptions{
				ModeFingerprints: settings.roomFingerprints,
				SelectHost: func(_ context.Context, _ backend.HostPlacementRequest, candidates []backend.HostCandidate) ([]string, error) {
					for _, candidate := range candidates {
						if candidate.Node.ID == node {
							sawCandidate = true
							if allowCandidate {
								return []string{node}, nil
							}
						}
					}
					return nil, nil
				},
			}); err != nil {
				t.Fatal(err)
			}
			if err := entry.PublishHost(ctx); err != nil {
				t.Fatal(err)
			}
			entryCtx, stopEntry := context.WithCancel(ctx)
			leaseDone := make(chan error, 1)
			go func() { leaseDone <- entry.RunHostLease(entryCtx, slog.Default()) }()
			defer func() {
				stopEntry()
				if err := <-leaseDone; err != nil {
					t.Errorf("matchmaker lease: %v", err)
				}
				work, finish := context.WithTimeout(context.Background(), 3*time.Second)
				defer finish()
				if err := entry.ReleaseHost(work); err != nil {
					t.Errorf("release matchmaker: %v", err)
				}
			}()

			lock, err := observer.DB().BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Rollback()
			if err := storage.LockScopeTx(ctx, lock, "profile", true); err != nil {
				t.Fatal(err)
			}
			var blocker int
			if err := lock.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&blocker); err != nil {
				t.Fatal(err)
			}
			ready, done := make(chan readyHostLog, 1), make(chan struct{})
			var exitErr error
			logger := slog.New(slog.NewJSONHandler(readyHostWriter{ready}, nil))
			go func() {
				defer close(done)
				exitErr = serve(ctx, args, logger, hostlifecycle.Hooks{})
			}()
			defer func() {
				cancel()
				_ = lock.Rollback()
				select {
				case <-done:
				case <-time.After(8 * time.Second):
					t.Error("starting host did not stop")
				}
			}()

			poll := time.NewTicker(25 * time.Millisecond)
			defer poll.Stop()
			for {
				var waiting bool
				err := observer.DB().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
					WHERE datname = current_database() AND query LIKE 'SELECT collection_key FROM storage_index_scopes %'
					AND $1 = ANY(pg_blocking_pids(pid)))`, blocker).Scan(&waiting)
				if err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				select {
				case <-ready:
					t.Fatal("room host became ready while the startup index lock was held")
				case <-done:
					t.Fatalf("room host stopped before reaching the index lock: %v", exitErr)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-poll.C:
				}
			}
			request := directory.CreateRoom{Name: "Startup placement", Mode: "arena"}
			assertUnpublished := func() {
				t.Helper()
				sawCandidate = false
				var present bool
				if err := observer.DB().QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM room_hosts WHERE id = $1)", node).Scan(&present); err != nil {
					t.Fatal(err)
				}
				_, err := entry.Create(ctx, owner.ID, request, rand.Text())
				if present || sawCandidate || !errors.Is(err, netcode.ErrRoomLocked) {
					t.Fatalf("unprepared host appeared in placement: registered=%t candidate=%t allocation=%v", present, sawCandidate, err)
				}
			}
			assertUnpublished()
			if !trial.invalid {
				// Keep preparation blocked beyond the 12-second host lease.
				select {
				case <-time.After(13 * time.Second):
				case <-done:
					t.Fatalf("room host stopped while preparing: %v", exitErr)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				assertUnpublished()
			}
			if err := lock.Rollback(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-ready:
				if trial.invalid {
					t.Fatal("room host became ready despite a conflicting index")
				}
			case <-done:
				if !trial.invalid || !errors.Is(exitErr, backend.ErrConflict) {
					t.Fatalf("unexpected startup exit: %v", exitErr)
				}
				assertUnpublished()
				return
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			allowCandidate = true
			room, err := entry.Create(ctx, owner.ID, request, rand.Text())
			if err != nil || room.Node.ID != node {
				t.Fatalf("prepared host did not accept allocation: %+v, %v", room, err)
			}
			cancel()
			<-done
			if exitErr != nil {
				t.Fatal(exitErr)
			}
		})
	}
}
