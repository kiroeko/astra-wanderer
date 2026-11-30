//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/catalog"
	"github.com/kiroeko/astra-wanderer/server/game/native"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestCLIReplaysCurrentCombatRooms(t *testing.T) {
	dll := os.Getenv("ASTRA_NATIVE_DLL")
	if dll == "" {
		t.Skip("set ASTRA_NATIVE_DLL or use the integration test script")
	}
	lib, err := native.Load(dll)
	if err != nil {
		t.Fatal(err)
	}
	sockets, err := gns.Load(dll)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := catalog.Load(catalog.Settings{}, "", catalog.RoomSettings(netcode.DefaultRoomConfig()), nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range registry.Modes(lib, nil, nil) {
		t.Run(mode.Key, func(t *testing.T) {
			cfg := netcode.DefaultServerConfig(nil)
			cfg.RequireReservations = true
			transport, err := sockets.Listen("127.0.0.1:0", cfg.MaxConnections, true)
			if err != nil {
				t.Fatal(err)
			}
			host, err := netcode.NewServer(transport, cfg)
			if err != nil {
				transport.Close()
				t.Fatal(err)
			}
			defer host.Close()
			dir := t.TempDir()
			options := mode.Options
			options.RecordDirectory = dir
			room, err := host.AddRoom(mode.Key, options)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			stopped := make(chan error, 1)
			go func() { stopped <- host.Run(ctx) }()
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			for tick, _ := room.State(); tick < 2; tick, _ = room.State() {
				select {
				case <-ticker.C:
				case <-ctx.Done():
					t.Fatalf("room did not publish two ticks: %v", room.Err())
				}
			}
			if err := host.Close(); err != nil {
				t.Fatal(err)
			}
			if err := <-stopped; err != nil {
				t.Fatal(err)
			}
			files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
			if err != nil || len(files) != 1 {
				t.Fatalf("expected one room journal, got %v (%v)", files, err)
			}
			if err := inspectReplay([]string{"-dll", dll, "-file", files[0]}); err != nil {
				t.Fatal(err)
			}
			if err := inspectReplay([]string{"-dll", dll, "-file", files[0], "-ticks", "2"}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
