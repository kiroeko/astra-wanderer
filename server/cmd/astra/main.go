//go:build amd64 && (windows || (linux && cgo))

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
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/hostlifecycle"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory/rediscache"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := clearPostgreSQLEnvironment(); err != nil {
		logger.Error("Astra stopped", "error", err)
		os.Exit(1)
	}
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
		if len(settings.Administrators) == 0 {
			return errors.New("configure at least one entry in administrators")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		store, err := settings.Database.openStore(ctx)
		if err != nil {
			return err
		}
		defer store.Close()
		if err := store.CheckSchema(ctx); err != nil {
			return err
		}
		accounts, err := store.ProvisionAdministrators(ctx, settings.Administrators)
		if err != nil {
			return err
		}
		logger.Info("Administrators provisioned", "accounts", len(accounts))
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
	if host.Drain < 0 || time.Duration(host.Drain) > time.Minute || (host.TLSCert == "") != (host.TLSKey == "") {
		return netip.AddrPort{}, errors.New("invalid serve configuration: check drain and TLS key pair")
	}
	for _, prefix := range host.TrustedProxyCIDRs {
		if !prefix.IsValid() || prefix.Addr().Is4In6() {
			return netip.AddrPort{}, errors.New("host.trusted_proxy_cidrs requires IPv4 or IPv6 CIDR prefixes")
		}
	}
	httpAddr, err := netip.ParseAddrPort(host.HTTP)
	if err != nil {
		return netip.AddrPort{}, fmt.Errorf("parse HTTP bind: %w", err)
	}
	if host.TLSCert == "" && !httpAddr.Addr().IsLoopback() {
		return netip.AddrPort{}, errors.New("provide HTTP TLS credentials for a non-loopback listener")
	}
	if host.PublicAPI == "" && httpAddr.Addr().IsUnspecified() {
		return netip.AddrPort{}, errors.New("set -public-api when binding HTTP to a wildcard address")
	}
	if !host.Role.AllowsRooms() {
		return netip.AddrPort{}, nil
	}
	if host.DirectIP && host.UDPCA != "" {
		return netip.AddrPort{}, errors.New("direct-IP UDP and a UDP certificate authority are mutually exclusive")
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
	verifiedRelease, err := settings.verifyReleaseArtifacts()
	if err != nil {
		return err
	}
	services, err := settings.externalServices()
	if err != nil {
		return err
	}
	redis, err := settings.Redis.client(host.Cluster)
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
	var room roomRuntime
	var releaseLease func() error
	closeResources := func() error {
		var result error
		if room.network != nil {
			result = errors.Join(result, room.network.Close())
			room.network = nil
		}
		if releaseLease != nil {
			result = errors.Join(result, releaseLease())
			releaseLease = nil
		}
		result = errors.Join(result, room.closeServices())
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
	if err := store.Configs.RegisterSegments(startup, game.AccountSegments()); err != nil {
		return fmt.Errorf("register account segments: %w", err)
	}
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
	if host.PublicAPI == "" {
		scheme := "http://"
		if host.TLSCert != "" {
			scheme = "https://"
		}
		host.PublicAPI = scheme + listener.Addr().String()
	}
	_, farmEnabled := settings.catalog.RoomConfigs()["farm"]
	if farmEnabled {
		if err := game.RegisterFarmConfig(startup, store.Configs); err != nil {
			return err
		}
	}
	gameService := settings.catalog.NewService(store, store.Configs)
	var applicationMetrics backend.ApplicationMetrics
	operations, err := gameplayOperations(gameService, farmEnabled, &applicationMetrics)
	if err != nil {
		return err
	}
	var modes []backend.Mode
	if host.Role.AllowsRooms() {
		modes, err = room.open(&settings, udpAddr, store, gameService)
		if err != nil {
			return err
		}
	} else {
		modes = settings.catalog.Definitions()
		host.PublicUDP = ""
	}
	rooms, err := backend.NewRooms(room.network, roomdirectory.Node{
		ID: host.Node, Role: host.Role, API: host.PublicAPI, UDP: host.PublicUDP, DirectIP: room.directIP, UDPIdentity: room.identity,
	}, modes)
	if err != nil {
		return err
	}
	if host.Cluster {
		var publicDirectoryCache roomdirectory.PublicPageCache
		if settings.Redis.PublicRoomDirectory {
			cache, err := rediscache.NewRedisPublicRoomCache(settings.Redis.URL)
			if err != nil {
				return fmt.Errorf("public room directory: %w", err)
			}
			resources = append(resources, cache.Close)
			publicDirectoryCache = cache
		}
		if err := rooms.ConfigureCluster(startup, store, services.clusterKey, backend.HostClusterOptions{
			Placement: host.Placement, ModeFingerprints: settings.roomFingerprints, PublicDirectoryCache: publicDirectoryCache,
		}); err != nil {
			return fmt.Errorf("configure room cluster: %w", err)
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
	var effectStats func() outbox.Stats
	var journalCapacity int
	if room.effects != nil {
		effectStats = room.effects.Stats
		journalCapacity = host.EffectJournalMaxPending
	}
	api, err := backend.NewAPI(store, rooms, backend.APIOptions{
		AdminOrigin: host.AdminOrigin, TrustedProxyCIDRs: host.TrustedProxyCIDRs, Logger: logger,
		Templates: settings.catalog.Templates().Public(),
		Rewards:   room.rewards, EffectStats: effectStats, PasswordReset: services.resetSender, UDPAuthority: room.authority, Platforms: services.platforms,
		GuestAuthEnabled: settings.GuestAuthEnabled, VerifyEmail: services.verifyEmailSender,
		ExportGameData: game.ExportAccountData, ImportGameData: game.PrepareAccountImportData, PurgeGameData: game.PurgeAccountData,
		AssetEvidence:      game.CheckAssetReconciliation,
		OperatorMFA:        services.operatorMFA,
		Operations:         operations,
		LiveBus:            liveBus,
		MetricsScrapeToken: settings.Metrics.ScrapeToken,
		ApplicationMetrics: &applicationMetrics,
		HostStartup: backend.HostStartupConfig{Source: configSource, FormatVersion: settings.Version, Release: verifiedRelease,
			HTTPBind: listener.Addr().(*net.TCPAddr).AddrPort(), UDPBind: room.udpBind,
			TLSEnabled: host.TLSCert != "", ReadHeaderTimeout: server.ReadHeaderTimeout, ReadTimeout: server.ReadTimeout,
			WriteTimeout: server.WriteTimeout, IdleTimeout: server.IdleTimeout, MaxHeaderBytes: server.MaxHeaderBytes,
			DrainTimeout: time.Duration(host.Drain), RewardCommitTimeout: time.Duration(host.RewardCommitTimeout),
			EffectJournalCapacity: journalCapacity, CPUProfiling: host.CPUProfiling},
		Collections: []backend.StorageCollection{
			{Key: "preferences", ClientWritable: true, Indexes: settings.StorageIndexes["preferences"]},
			{Key: "profile", PublicRead: true, ClientWritable: true, Indexes: settings.StorageIndexes["profile"]},
			{Key: "progress", Indexes: settings.StorageIndexes["progress"]},
		},
	})
	if err != nil {
		return err
	}
	gameplayHost := gameplayRooms{rooms}
	gameService.Exploration = gameplayHost
	gameService.FarmWorld = rooms
	gameService.EditableWorld = gameplayHost
	gameService.Passages = gameplayHost
	gameService.BindSettlementSignal(rooms.SignalPersonalResult)
	gameService.RegisterRoutes(api)
	prepare, finishPrepare := context.WithTimeout(stop, time.Minute)
	err = api.PreparePersistence(prepare)
	finishPrepare()
	if err != nil {
		return fmt.Errorf("prepare service persistence: %w", err)
	}
	server.Handler = api
	server.ConnState = api.ObserveHTTPConnection
	finishStartup()
	return supervise(stop, logger, server, listener, host, liveBus != nil, room.network, rooms, api, room.refreshUDP, hooks, func() error {
		// Run has already stopped the transport and returned its close result.
		room.network = nil
		return closeResources()
	})
}

func supervise(stop context.Context, logger *slog.Logger, server *http.Server, listener net.Listener,
	host *hostSettings, redisConfigured bool, network *netcode.Server, rooms *backend.Rooms, api *backend.API, refreshUDP func() error,
	hooks hostlifecycle.Hooks, closeResources func() error) error {
	runCtx, cancel := context.WithCancel(context.Background())
	var workers sync.WaitGroup
	defer func() {
		cancel()
		_ = server.Close()
		workers.Wait()
	}()
	httpDone := make(chan error, 1)
	var networkDone chan error
	if network != nil {
		finished := make(chan error, 1)
		networkDone = finished
		go func() { finished <- network.Run(runCtx) }()
	}
	accepting := make(chan struct{})
	go func() {
		starting := &startupListener{Listener: listener, accepting: accepting}
		if host.TLSCert != "" {
			httpDone <- server.ServeTLS(starting, host.TLSCert, host.TLSKey)
			return
		}
		httpDone <- server.Serve(starting)
	}()
	select {
	case <-accepting:
	case err := <-httpDone:
		return err
	case err := <-networkDone:
		return err
	case <-stop.Done():
		return nil
	}
	if host.Cluster {
		// Persistence preparation may outlast a lease. Publish only after the
		// HTTP server has entered its accept loop, with a fresh startup budget.
		publish, finish := context.WithTimeout(stop, 10*time.Second)
		err := rooms.PublishHost(publish)
		finish()
		if err != nil {
			return fmt.Errorf("publish room host: %w", err)
		}
	}
	liveCtx, stopLive := context.WithCancel(runCtx)
	defer stopLive()
	matchCtx, stopMatching := context.WithCancel(runCtx)
	defer stopMatching()
	workers.Go(func() { api.RunLive(liveCtx) })
	workers.Go(func() { api.Matchmaker().Run(matchCtx) })
	workers.Go(func() { rooms.RunMaintenance(runCtx, logger) })
	for _, run := range []func(context.Context){
		api.RunAuthMaintenance, api.RunAccountDeletions, api.RunAccountReceiptExpiry,
		api.RunChatExpiry, api.RunOnlineNotificationExpiry, api.RunStreamExpiry, api.RunRealtimeDisconnectExpiry,
		api.RunScoreboardResets, api.RunTournamentLifecycle, api.RunTournamentSettlements, api.RunAnnouncements, api.RunAnalyticsMaintenance,
		api.RunPartyMaintenance, api.RunRewardDelivery, api.RunCommerceMaintenance,
		api.RunRoomChatProjection, api.RunWorldProjection,
	} {
		workers.Go(func() { run(runCtx) })
	}
	leaseExited := make(chan error, 1)
	var leaseDone <-chan error = leaseExited
	workers.Go(func() { leaseExited <- rooms.RunHostLease(runCtx, logger) })
	logger.Info("Astra ready", "node", host.Node, "role", host.Role, "http", host.PublicAPI, "udp", host.PublicUDP, "redis_configured", redisConfigured)
	var renew <-chan time.Time
	if refreshUDP != nil {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		renew = ticker.C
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
		case err := <-leaseDone:
			result = err
			leaseDone = nil
			running = false
		case <-renew:
			if err := refreshUDP(); err != nil {
				logger.Error("GNS host certificate renewal failed", "error", err)
			}
		}
	}
	stopMatching()
	grace := time.Duration(host.Drain)
	return hooks.Shutdown(context.WithoutCancel(stop), time.Second, func() error {
		ctx, finish := context.WithTimeout(context.Background(), grace+5*time.Second)
		defer finish()
		result = errors.Join(result, api.CloseCPUProfiler(ctx))
		if networkDone != nil {
			logger.Info("Draining game rooms", "grace", grace)
			var deadline time.Time
			if grace > 0 && rooms.LeaseActive() {
				deadline = time.Now().Add(grace)
			}
			result = errors.Join(result, rooms.BeginShutdown(ctx, deadline))
			timer := time.NewTimer(time.Until(deadline))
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
				case err := <-leaseDone:
					result = errors.Join(result, err)
					leaseDone = nil
					draining = false
				}
			}
			timer.Stop()
		} else if network == nil {
			result = errors.Join(result, rooms.Drain(ctx))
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
		var reaped, flushed error
		workers.Go(func() { reaped = rooms.Reap(settle) })
		workers.Go(func() { flushed = api.FlushRewards(settle) })
		workers.Wait()
		result = errors.Join(result, reaped, flushed)
		if httpDone != nil {
			if err := <-httpDone; !errors.Is(err, http.ErrServerClosed) {
				result = errors.Join(result, err)
			}
		}
		return errors.Join(result, closeResources())
	})
}

type startupListener struct {
	net.Listener
	accepting chan struct{}
}

func (l *startupListener) Accept() (net.Conn, error) {
	if l.accepting != nil {
		close(l.accepting)
		l.accepting = nil
	}
	return l.Listener.Accept()
}

func defaultNativeLibraryPath() string {
	filename, buildDirectory := "astra_native.dll", "Release"
	if runtime.GOOS == "linux" {
		filename, buildDirectory = "libastra_native.so", "linux-amd64"
	}
	if executable, err := os.Executable(); err == nil {
		bundled := filepath.Join(filepath.Dir(executable), filename)
		if info, err := os.Stat(bundled); err == nil && !info.IsDir() {
			return bundled
		}
	}
	return filepath.Join("out", "bridge", buildDirectory, filename)
}
