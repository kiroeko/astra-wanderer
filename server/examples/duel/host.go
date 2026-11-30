//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package duel

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

type Config struct {
	DatabaseDSN   string `json:"database_dsn"`
	NativeLibrary string `json:"native_library"`
	HTTP          string `json:"http"`
	UDP           string `json:"udp"`
}

type Endpoints struct {
	HTTP, UDP, Node string
}

// Serve runs a combined duel host with a production room lease and durable
// matching. The direct-IP transport and HTTP listener are local to this machine.
func Serve(ctx context.Context, config Config, logger *slog.Logger, ready func(Endpoints)) error {
	if logger == nil {
		logger = slog.Default()
	}
	if config.HTTP == "" {
		config.HTTP = "127.0.0.1:0"
	}
	if config.UDP == "" {
		config.UDP = "127.0.0.1:0"
	}
	for _, address := range []string{config.HTTP, config.UDP} {
		if endpoint, err := netip.ParseAddrPort(address); err != nil || !endpoint.Addr().IsLoopback() {
			return errors.New("duel host requires numeric loopback HTTP and UDP addresses")
		}
	}
	store, err := backend.OpenStore(ctx, config.DatabaseDSN)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := checkSchema(ctx, store.DB()); err != nil {
		return fmt.Errorf("check duel schema: %w", err)
	}
	listener, err := net.Listen("tcp", config.HTTP)
	if err != nil {
		return err
	}
	defer listener.Close()
	sockets, err := gns.Load(config.NativeLibrary)
	if err != nil {
		return err
	}
	networkConfig := netcode.DefaultServerConfig(nil)
	networkConfig.RequireReservations = true
	transport, err := sockets.Listen(config.UDP, networkConfig.MaxConnections, true)
	if err != nil {
		return err
	}
	network, err := netcode.NewServer(transport, networkConfig)
	if err != nil {
		return errors.Join(err, transport.Close())
	}
	defer func() {
		if network != nil {
			_ = network.Close()
		}
	}()
	udp := netip.MustParseAddrPort(config.UDP)
	endpoint := Endpoints{HTTP: "http://" + listener.Addr().String(),
		UDP: netip.AddrPortFrom(udp.Addr(), transport.Port()).String(), Node: "duel"}
	rooms, err := backend.NewRooms(network, directory.Node{ID: endpoint.Node, Role: directory.NodeCombined,
		API: endpoint.HTTP, UDP: endpoint.UDP, DirectIP: true}, []backend.Mode{{Key: "duel", Name: "Duel", Options: roomOptions()}})
	if err != nil {
		return err
	}
	if err := rooms.ConfigurePersistence(store); err != nil {
		return err
	}
	if err := rooms.ConfigureCluster(ctx, store, rand.Text()+rand.Text(), backend.HostClusterOptions{}); err != nil {
		return err
	}
	matches, err := backend.NewMatchmaker(store.DB(), rooms,
		func(ctx context.Context, account string, request matchmaking.Request, _ int) ([]backend.Character, error) {
			if request.PartyID != "" {
				return nil, identity.ErrForbidden
			}
			profile, err := store.Character(ctx, account, request.CharacterID)
			if err != nil {
				return nil, err
			}
			return []backend.Character{profile}, nil
		}, func(context.Context) (backend.MatchQueueSettings, error) {
			return backend.MatchQueueSettings{MaxGroups: 128, TicketLife: time.Minute}, nil
		}, logger)
	if err != nil {
		return err
	}
	handler, err := routes(store, rooms, matches, logger)
	if err != nil {
		return err
	}
	httpServer := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second}
	// StartHost now owns the transport, including failed startup.
	network = nil
	return run(ctx, endpoint, listener, httpServer, rooms, matches, logger, ready)
}

func run(ctx context.Context, endpoint Endpoints, listener net.Listener, httpServer *http.Server,
	rooms *backend.Rooms, matches *backend.Matchmaker, logger *slog.Logger, ready func(Endpoints),
) error {
	host, err := rooms.StartHost(ctx, listener, httpServer, httpServer.Serve, logger)
	if err != nil {
		return err
	}
	workerCtx, stopWorkers := context.WithCancel(ctx)
	defer stopWorkers()
	var workers sync.WaitGroup
	workers.Go(func() { matches.Run(workerCtx) })
	workers.Go(func() { rooms.RunMaintenance(workerCtx, logger) })
	if ready != nil {
		ready(endpoint)
	}
	select {
	case <-ctx.Done():
	case <-host.Done():
	}
	stopWorkers()
	drain := host.BeginShutdown(4 * time.Second)
	return errors.Join(drain, host.FinishShutdown(nil, func() error {
		workers.Wait()
		settle, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		return rooms.Reap(settle)
	}))
}
