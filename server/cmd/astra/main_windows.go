//go:build windows && amd64

// Command astra runs the PostgreSQL-backed service and its UDP room host.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/native"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/hostlifecycle"
	"github.com/kiroeko/astra-wanderer/server/platform/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/outbox"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(os.Args[1:], logger); err != nil {
		logger.Error("Astra stopped", "error", err)
		os.Exit(1)
	}
}

func run(args []string, logger *slog.Logger) error {
	command := "serve"
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		command, args = args[0], args[1:]
	}
	switch command {
	case "check-config":
		return checkConfig(args, os.Stdout)
	case "replay":
		return inspectReplay(args)
	case "udp-keygen":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		output := flags.String("out", "", "path for a new GNS authority key")
		if err := flags.Parse(args); err != nil {
			return flagResult(err)
		}
		if *output == "" || flags.NArg() != 0 {
			return errors.New("udp-keygen requires -out with a new key path")
		}
		return backend.GenerateUDPAuthority(*output)
	case "migrate":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		configPath := configPathFlag(flags)
		if err := flags.Parse(args); err != nil {
			return flagResult(err)
		}
		if flags.NArg() != 0 {
			return errors.New("unexpected positional argument for migrate")
		}
		settings, err := loadConfigFile(*configPath)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		store, err := settings.Database.openStore(ctx)
		if err != nil {
			return err
		}
		defer store.Close()
		if err := store.Migrate(ctx); err != nil {
			return err
		}
		if err := game.Migrate(ctx, store); err != nil {
			return err
		}
		logger.Info("PostgreSQL migrations applied")
		return nil
	case "provision-admin":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		configPath := configPathFlag(flags)
		email := flags.String("email", "", "operator email")
		name := flags.String("name", "管理员", "display name")
		if err := flags.Parse(args); err != nil {
			return flagResult(err)
		}
		if flags.NArg() != 0 {
			return errors.New("unexpected positional argument for provision-admin")
		}
		settings, err := loadConfigFile(*configPath)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		store, err := settings.Database.openStore(ctx)
		if err != nil {
			return err
		}
		defer store.Close()
		if err := store.CheckSchema(ctx); err != nil {
			return err
		}
		account, err := store.CreateAccount(ctx, *email, *name, os.Getenv("ASTRA_ADMIN_PASSWORD"), backend.Admin)
		if err != nil {
			return err
		}
		logger.Info("Administrator provisioned", "account_id", account.ID)
		return nil
	case "serve":
		stop, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return serve(stop, args, logger, hostlifecycle.Hooks{})
	default:
		return fmt.Errorf("unknown command %q, use serve, check-config, migrate, provision-admin, udp-keygen or replay", command)
	}
}

func flagResult(err error) error {
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return err
}

func (host hostSettings) checkedBindings() (netip.AddrPort, error) {
	if host.Drain < 0 || time.Duration(host.Drain) > time.Minute || (host.TLSCert == "") != (host.TLSKey == "") || host.DirectIP && host.UDPCA != "" {
		return netip.AddrPort{}, errors.New("invalid serve configuration: check drain, TLS key pair and UDP mode")
	}
	httpAddr, err := netip.ParseAddrPort(host.HTTP)
	if err != nil {
		return netip.AddrPort{}, fmt.Errorf("parse HTTP bind: %w", err)
	}
	if host.TLSCert == "" && !httpAddr.Addr().IsLoopback() {
		return netip.AddrPort{}, errors.New("provide HTTP TLS credentials for a non-loopback listener")
	}
	udpAddr, err := netip.ParseAddrPort(host.UDP)
	if err != nil {
		return netip.AddrPort{}, fmt.Errorf("parse UDP bind: %w", err)
	}
	advertisedUDP := udpAddr.Addr()
	if host.PublicUDP != "" {
		advertised, err := netip.ParseAddrPort(host.PublicUDP)
		if err != nil || advertised.Port() == 0 || advertised.Addr().IsUnspecified() {
			return netip.AddrPort{}, errors.New("invalid advertised UDP address")
		}
		advertisedUDP = advertised.Addr()
	} else if udpAddr.Addr().IsUnspecified() {
		return netip.AddrPort{}, errors.New("set -public-udp when binding UDP to a wildcard address")
	}
	if host.PublicAPI == "" && httpAddr.Addr().IsUnspecified() {
		return netip.AddrPort{}, errors.New("set -public-api when binding HTTP to a wildcard address")
	}
	if host.UDPCA == "" && !host.DirectIP && (!udpAddr.Addr().IsLoopback() || !advertisedUDP.IsLoopback()) {
		return netip.AddrPort{}, errors.New("provide -udp-ca for public UDP, or explicitly enable -direct-ip on a trusted LAN")
	}
	if host.UDPCA != "" && !advertisedUDP.IsLoopback() &&
		!strings.HasPrefix(host.PublicAPI, "https://") && !(host.PublicAPI == "" && host.TLSCert != "") {
		return netip.AddrPort{}, errors.New("authenticated public UDP requires an HTTPS API origin")
	}
	return udpAddr, nil
}

func serve(stop context.Context, args []string, logger *slog.Logger, hooks hostlifecycle.Hooks) (serveErr error) {
	settings, err := loadServeSettings(args)
	if err != nil {
		return flagResult(err)
	}
	host := &settings.Host
	udpAddr, err := host.checkedBindings()
	if err != nil {
		return err
	}
	services, err := settings.externalServices(os.LookupEnv)
	if err != nil {
		return err
	}
	redis, err := settings.Redis.client(os.LookupEnv)
	if err != nil {
		return err
	}

	startup, finishStartup := context.WithTimeout(stop, 10*time.Second)
	defer finishStartup()
	var liveBus backend.LiveWakeBus
	var resources []func() error
	if redis != nil {
		liveBus = redis
		resources = append(resources, redis.Close)
	}
	store, err := settings.Database.openStore(startup)
	if err != nil {
		if redis != nil {
			return errors.Join(err, redis.Close())
		}
		return err
	}
	resources = append(resources, store.Close)
	var closeNetwork, releaseLease func() error
	closeResources := func() error {
		var result error
		if closeNetwork != nil {
			result = errors.Join(result, closeNetwork())
			closeNetwork = nil
		}
		if releaseLease != nil {
			result = errors.Join(result, releaseLease())
			releaseLease = nil
		}
		for index := len(resources) - 1; index >= 0; index-- {
			result = errors.Join(result, resources[index]())
		}
		resources = nil
		return result
	}
	defer func() { serveErr = errors.Join(serveErr, closeResources()) }()
	if err := store.CheckSchema(startup); err != nil {
		return err
	}
	if err := game.CheckSchema(startup, store); err != nil {
		return err
	}
	if host.DLL == "" {
		host.DLL = defaultDLLPath()
	}
	library, err := native.Load(host.DLL)
	if err != nil {
		return err
	}
	sockets, err := gns.Load(host.DLL)
	if err != nil {
		return err
	}
	config := settings.Network.config()
	allowDirect := host.UDPCA == ""
	var authority *backend.UDPAuthority
	var udpIdentity string
	var refreshUDP func() error
	if host.UDPCA != "" {
		authority, err = backend.LoadUDPAuthority(host.UDPCA)
		if err != nil {
			return fmt.Errorf("load UDP certificate authority: %w", err)
		}
		udpIdentity = backend.UDPHostIdentity(host.Node)
		request, err := sockets.CertificateRequest()
		if err != nil {
			return err
		}
		resources = append(resources, sockets.ClearCredentials)
		refreshUDP = func() error {
			credentials, err := authority.HostCredentials(request, host.Node)
			if err != nil {
				return err
			}
			return sockets.SetCertificate(credentials.Authority, credentials.Certificate)
		}
		if err := refreshUDP(); err != nil {
			return err
		}
	}
	transport, err := sockets.Listen(host.UDP, config.MaxConnections, allowDirect)
	if err != nil {
		return err
	}
	network, err := netcode.NewServer(transport, config)
	if err != nil {
		return errors.Join(err, transport.Close())
	}
	closeNetwork = network.Close
	listener, err := net.Listen("tcp", host.HTTP)
	if err != nil {
		return err
	}
	resources = append(resources, func() error {
		if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			return err
		}
		return nil
	})
	if host.PublicUDP == "" {
		host.PublicUDP = netip.AddrPortFrom(udpAddr.Addr(), transport.Port()).String()
	}
	if host.PublicAPI == "" {
		scheme := "http://"
		if host.TLSCert != "" {
			scheme = "https://"
		}
		host.PublicAPI = scheme + listener.Addr().String()
	}
	rewards := backend.NewRewardQueue(store, time.Duration(host.RewardCommitTimeout))
	if _, enabled := settings.catalog.Configs["farm"]; enabled {
		if err := game.RegisterFarmConfig(startup, store); err != nil {
			return err
		}
	}
	gameService := &game.Service{Store: store, Layouts: settings.catalog.Layouts}
	effects, err := outbox.Open(host.effectJournalPath(), map[string]outbox.Handler{
		game.GuardDropKind: gameService.PersistGuardDrops,
	}, time.Duration(host.RewardCommitTimeout), host.EffectJournalMaxPending,
		outbox.BatchDelivery{Kind: game.GuardDropKind, Handle: gameService.PersistGuardDropBatch})
	if err != nil {
		return fmt.Errorf("open durable effect journal: %w", err)
	}
	resources = append(resources, effects.Close)
	modes := settings.catalog.Modes(library, rewards, effects)
	if host.RecordDirectory != "" {
		if err := os.MkdirAll(host.RecordDirectory, 0700); err != nil {
			return fmt.Errorf("create replay directory: %w", err)
		}
		for i := range modes {
			modes[i].Options.RecordDirectory = host.RecordDirectory
			modes[i].Options.RecordQueueSize = 64
		}
	}
	rooms, err := backend.NewRooms(network, backend.Node{
		ID: host.Node, API: host.PublicAPI, UDP: host.PublicUDP, DirectIP: allowDirect, UDPIdentity: udpIdentity,
	}, modes)
	if err != nil {
		return err
	}
	if host.Cluster {
		if err := rooms.EnableCluster(startup, store, services.clusterKey, backend.HostClusterOptions{Placement: host.Placement}); err != nil {
			return fmt.Errorf("register room host: %w", err)
		}
		releaseLease = func() error {
			cleanup, finish := context.WithTimeout(context.Background(), 3*time.Second)
			defer finish()
			return rooms.ReleaseHost(cleanup)
		}
	}
	server := &http.Server{
		ReadHeaderTimeout: 4 * time.Second, ReadTimeout: 8 * time.Second,
		WriteTimeout: 8 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10,
	}
	configSource := backend.HostConfigDefaults
	if settings.source != "" {
		configSource = backend.HostConfigFile
	}
	api, err := backend.NewAPI(store, rooms, backend.APIOptions{
		AdminOrigin: host.AdminOrigin, Logger: logger,
		Templates: settings.catalog.Templates,
		Rewards:   rewards, EffectStats: effects.Stats, PasswordReset: services.resetSender, UDPAuthority: authority, Platforms: services.platforms,
		OperatorMFA: services.operatorMFA,
		LiveBus:     liveBus,
		HostStartup: backend.HostStartupConfig{Source: configSource, FormatVersion: settings.Version,
			HTTPBind: listener.Addr().(*net.TCPAddr).AddrPort(), UDPBind: netip.AddrPortFrom(udpAddr.Addr(), transport.Port()),
			TLSEnabled: host.TLSCert != "", ReadHeaderTimeout: server.ReadHeaderTimeout, ReadTimeout: server.ReadTimeout,
			WriteTimeout: server.WriteTimeout, IdleTimeout: server.IdleTimeout, MaxHeaderBytes: server.MaxHeaderBytes,
			DrainTimeout: time.Duration(host.Drain), RewardCommitTimeout: time.Duration(host.RewardCommitTimeout),
			EffectJournalCapacity: host.EffectJournalMaxPending},
		Collections: []backend.StorageCollection{
			{Key: "preferences", ClientWritable: true, Indexes: settings.StorageIndexes["preferences"]},
			{Key: "profile", PublicRead: true, ClientWritable: true, Indexes: settings.StorageIndexes["profile"]},
			{Key: "progress", Indexes: settings.StorageIndexes["progress"]},
		},
	})
	if err != nil {
		return err
	}
	gameService.Rooms = rooms
	gameService.RegisterFarmRoutes(api)
	gameService.RegisterExplorationRoutes(api)
	server.Handler = api
	finishStartup()
	logger.Info("Astra ready", "node", host.Node, "http", host.PublicAPI, "udp", host.PublicUDP, "redis_configured", liveBus != nil)
	return supervise(stop, logger, server, listener, host.TLSCert, host.TLSKey, network, rooms, api, time.Duration(host.Drain), refreshUDP, hooks, func() error {
		// Run has already stopped the transport and returned its close result.
		closeNetwork = nil
		return closeResources()
	})
}

func supervise(stop context.Context, logger *slog.Logger, server *http.Server, listener net.Listener, cert, key string,
	network *netcode.Server, rooms *backend.Rooms, api *backend.API, grace time.Duration, refreshUDP func() error,
	hooks hostlifecycle.Hooks, closeResources func() error) error {
	runCtx, cancel := context.WithCancel(context.Background())
	liveCtx, stopLive := context.WithCancel(runCtx)
	defer stopLive()
	var workers sync.WaitGroup
	workers.Add(4)
	go func() {
		defer workers.Done()
		api.RunLive(liveCtx)
	}()
	go func() {
		defer workers.Done()
		api.RunAuthMaintenance(runCtx)
	}()
	go func() {
		defer workers.Done()
		api.RunScoreboardResets(runCtx)
	}()
	go func() {
		defer workers.Done()
		api.RunTournamentLifecycle(runCtx)
	}()
	defer func() {
		cancel()
		workers.Wait()
	}()
	httpDone, networkDone := make(chan error, 1), make(chan error, 1)
	go func() { networkDone <- network.Run(runCtx) }()
	go func() {
		if cert != "" {
			httpDone <- server.ServeTLS(listener, cert, key)
			return
		}
		httpDone <- server.Serve(listener)
	}()
	reap := time.NewTicker(2 * time.Second)
	defer reap.Stop()
	var renew <-chan time.Time
	if refreshUDP != nil {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		renew = ticker.C
	}
	flushRewards := func() {
		work, done := context.WithTimeout(runCtx, time.Second)
		defer done()
		if err := api.FlushRewards(work); err != nil {
			logger.Error("Reward settlement delayed", "error", err)
		}
	}
	var result error
	for running := true; running; {
		select {
		case <-stop.Done():
			running = false
		case err := <-httpDone:
			result = err
			httpDone = nil
			running = false
		case err := <-networkDone:
			result = err
			networkDone = nil
			running = false
		case <-api.RewardWake():
			flushRewards()
		case <-renew:
			if err := refreshUDP(); err != nil {
				logger.Error("GNS host certificate renewal failed", "error", err)
			}
		case <-reap.C:
			work, done := context.WithTimeout(runCtx, time.Second)
			api.Maintain(work)
			done()
			if !rooms.LeaseActive() {
				result = errors.New("room host lease expired")
				running = false
			}
		}
	}
	return hooks.Shutdown(context.WithoutCancel(stop), time.Second, func() error {
		ctx, finish := context.WithTimeout(context.Background(), grace+5*time.Second)
		defer finish()
		if networkDone != nil {
			logger.Info("Draining game rooms", "grace", grace)
			result = errors.Join(result, rooms.Drain(ctx))
			timer := time.NewTimer(grace)
			for draining := true; draining; {
				select {
				case <-timer.C:
					draining = false
				case <-ctx.Done():
					draining = false
				case err := <-networkDone:
					result = errors.Join(result, err)
					networkDone = nil
					draining = false
				case <-api.RewardWake():
					flushRewards()
				case <-reap.C:
					work, done := context.WithTimeout(ctx, time.Second)
					api.Maintain(work)
					done()
					draining = rooms.LeaseActive() && ctx.Err() == nil
				}
			}
			timer.Stop()
		}
		stopLive()
		if err := server.Shutdown(ctx); err != nil {
			result = errors.Join(result, err, server.Close())
		}
		cancel()
		if networkDone != nil {
			result = errors.Join(result, <-networkDone)
		}
		workers.Wait()
		settle, finishSettlement := context.WithTimeout(context.Background(), 5*time.Second)
		defer finishSettlement()
		result = errors.Join(result, rooms.Reap(settle), api.FlushRewards(settle))
		if httpDone != nil {
			if err := <-httpDone; !errors.Is(err, http.ErrServerClosed) {
				result = errors.Join(result, err)
			}
		}
		return errors.Join(result, closeResources())
	})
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
