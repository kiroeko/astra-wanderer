//go:build amd64 && (windows || (linux && cgo))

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
	defer network.Close()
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
	return run(ctx, endpoint, listener, network, httpServer, rooms, matches, logger, ready)
}

func run(ctx context.Context, endpoint Endpoints, listener net.Listener, network *netcode.Server, httpServer *http.Server,
	rooms *backend.Rooms, matches *backend.Matchmaker, logger *slog.Logger, ready func(Endpoints),
) (result error) {
	networkCtx, stopNetwork := context.WithCancel(context.WithoutCancel(ctx))
	workerCtx, stopWorkers := context.WithCancel(ctx)
	var serving, workers sync.WaitGroup
	failures := make(chan error, 3)
	serving.Go(func() {
		if err := network.Run(networkCtx); err != nil {
			failures <- err
		}
	})
	serving.Go(func() {
		if err := httpServer.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			failures <- err
		}
	})
	defer func() {
		stopWorkers()
		workers.Wait()
		shutdown, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdown); err != nil {
			result = errors.Join(result, err, httpServer.Close())
		}
		result = errors.Join(result, rooms.Drain(shutdown))
		stopNetwork()
		serving.Wait()
		result = errors.Join(result, rooms.ReleaseHost(shutdown))
	}()
	if err := rooms.PublishHost(ctx); err != nil {
		return err
	}
	workers.Go(func() { matches.Run(workerCtx) })
	workers.Go(func() { rooms.RunMaintenance(workerCtx, logger) })
	workers.Go(func() {
		if err := rooms.RunHostLease(workerCtx, logger); err != nil {
			failures <- err
		}
	})
	if ready != nil {
		ready(endpoint)
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-failures:
		return err
	}
}
