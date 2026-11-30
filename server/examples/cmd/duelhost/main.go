//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/kiroeko/astra-wanderer/server/examples/duel"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		slog.Error("Duel host failed", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "migrate" && args[0] != "serve" {
		return errors.New("usage: duelhost <migrate|serve> -config <file>")
	}
	options := flag.NewFlagSet(args[0], flag.ContinueOnError)
	path := options.String("config", "../configs/duel.local.json", "path to the duel host configuration")
	if err := options.Parse(args[1:]); err != nil {
		return err
	}
	encoded, err := os.ReadFile(*path)
	if err != nil {
		return err
	}
	var config duel.Config
	if err := json.Unmarshal(encoded, &config); err != nil {
		return err
	}
	if args[0] == "migrate" {
		return duel.Migrate(ctx, config.DatabaseDSN)
	}
	return duel.Serve(ctx, config, slog.Default(), func(endpoint duel.Endpoints) {
		slog.Info("Duel host ready", "http", endpoint.HTTP, "udp", endpoint.UDP, "node", endpoint.Node)
	})
}
