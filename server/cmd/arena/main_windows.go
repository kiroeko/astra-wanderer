//go:build windows && amd64

// Command arena hosts the local Windows combat example.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/game/native"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func main() {
	host := flag.String("listen", "127.0.0.1", "bind IP address")
	port := flag.Uint("port", 7000, "UDP port (0 selects a free port)")
	dll := flag.String("dll", "", "Astra native DLL path")
	record := flag.String("record", "", "optional path for the room replay recording")
	trace := flag.String("combat-trace", "", "optional new JSONL path for combat timing diagnostics")
	flag.Parse()
	if err := run(*host, *port, *dll, *record, *trace); err != nil {
		log.Fatal(err)
	}
}

func run(host string, port uint, dll, record, trace string) (runErr error) {
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("invalid bind IP address: %w", err)
	}
	if port > 65535 {
		return errors.New("invalid UDP port")
	}
	if dll == "" {
		dll = defaultDLLPath()
	}
	lib, err := native.Load(dll)
	if err != nil {
		return err
	}
	sockets, err := gns.Load(dll)
	if err != nil {
		return err
	}
	cfg := netcode.DefaultServerConfig(func(_ string, ticket []byte) (netcode.Admission, error) {
		principal := string(ticket)
		switch principal {
		case "local-player", "local-player-2":
			return netcode.Admission{Principal: principal}, nil
		default:
			return netcode.Admission{}, errors.New("invalid local development ticket")
		}
	})
	cfg.SplitReliableLanes = true
	if trace != "" {
		cfg.ActionTrace, err = netcode.OpenActionTrace(trace, "local-arena")
		if err != nil {
			return fmt.Errorf("open combat trace: %w", err)
		}
		defer func() { runErr = errors.Join(runErr, cfg.ActionTrace.Close()) }()
	}
	transport, err := sockets.Listen(net.JoinHostPort(ip.String(), strconv.FormatUint(uint64(port), 10)), cfg.MaxConnections, true)
	if err != nil {
		return err
	}
	server, err := netcode.NewServer(transport, cfg)
	if err != nil {
		return errors.Join(err, transport.Close())
	}
	defer server.Close()

	room := netcode.DefaultRoomConfig()
	room.MaxPlayers = native.ArenaPlayerCapacity
	options := netcode.RoomOptions{Config: room, NewWorld: lib.NewArena, Actions: native.ArenaActions()}
	if record != "" {
		file, err := os.OpenFile(record, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		// Run closes the recording before returning. Close also covers setup errors.
		defer file.Close()
		options.Record = file
		options.RecordQueueSize = 64
		options.Ruleset = native.ArenaRuleset
	}
	if _, err := server.AddRoom("arena", options); err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	fmt.Printf("Listening on %s (room arena)\n", net.JoinHostPort(ip.String(), strconv.Itoa(int(transport.Port()))))
	return server.Run(ctx)
}

func defaultDLLPath() string {
	if executable, err := os.Executable(); err == nil {
		bundled := filepath.Join(filepath.Dir(executable), "astra_native.dll")
		if info, err := os.Stat(bundled); err == nil && !info.IsDir() {
			return bundled
		}
	}
	return "out/bridge/Release/astra_native.dll"
}
