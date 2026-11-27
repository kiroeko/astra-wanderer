//go:build windows && amd64

// Command arena hosts the local Windows combat example.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"

	netcode "github.com/kiroeko/astra-wanderer/server"
	"github.com/kiroeko/astra-wanderer/server/native"
)

func main() {
	address := flag.Uint("port", 7000, "loopback UDP port (0 selects a free port)")
	dll := flag.String("dll", "out/bridge/Release/astra_native.dll", "Astra native DLL")
	record := flag.String("record", "", "optional path for the room replay recording")
	flag.Parse()
	if err := run(*address, *dll, *record); err != nil {
		log.Fatal(err)
	}
}

func run(port uint, dll, record string) error {
	if port > 65535 {
		return errors.New("invalid UDP port")
	}
	lib, err := native.Load(dll)
	if err != nil {
		return err
	}
	cfg := netcode.DefaultServerConfig(func(_ string, ticket []byte) (netcode.Admission, error) {
		if string(ticket) != "local-player" {
			return netcode.Admission{}, errors.New("invalid local development ticket")
		}
		return netcode.Admission{Principal: "local-player"}, nil
	})
	transport, err := lib.Listen(fmt.Sprintf("127.0.0.1:%d", port), cfg.MaxConnections, true)
	if err != nil {
		return err
	}
	server, err := netcode.NewServer(transport, cfg)
	if err != nil {
		return errors.Join(err, transport.Close())
	}
	defer server.Close()

	room := netcode.DefaultRoomConfig()
	room.MaxPlayers = 1
	options := netcode.RoomOptions{Config: room, NewWorld: lib.NewArena}
	if record != "" {
		file, err := os.OpenFile(record, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		// Run closes the recording before returning. Close also covers setup errors.
		defer file.Close()
		options.Record = file
	}
	if _, err := server.AddRoom("arena", options); err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	fmt.Printf("Listening on 127.0.0.1:%d (room arena)\n", transport.Port())
	return server.Run(ctx)
}
