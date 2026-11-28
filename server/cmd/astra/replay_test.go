//go:build amd64 && (windows || (linux && cgo))

package main

import (
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"os"
	"path/filepath"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/native"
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
	layouts, err := exploration.Load("")
	if err != nil {
		t.Fatal(err)
	}
	initial, err := layouts[0].RoomInitial()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []struct {
		name, rules string
		initial     []byte
		create      netcode.WorldFactory
	}{{"arena", native.ArenaRuleset, nil, lib.NewArena}, {"expedition", native.ExpeditionRuleset, initial, lib.NewExpedition}} {
		t.Run(mode.name, func(t *testing.T) {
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
			_, err = host.AddRoom(mode.name, netcode.RoomOptions{Config: netcode.DefaultRoomConfig(),
				Ruleset: mode.rules, RecordDirectory: dir, NewWorld: mode.create, Initial: mode.initial})
			if err != nil {
				t.Fatal(err)
			}
			if err := host.Close(); err != nil {
				t.Fatal(err)
			}
			files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
			if err != nil || len(files) != 1 {
				t.Fatalf("expected one room journal, got %v (%v)", files, err)
			}
			if err := inspectReplay([]string{"-dll", dll, "-file", files[0]}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
