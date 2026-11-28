//go:build windows && amd64

// Command astra runs the MySQL-backed service and its UDP room host.
package main

import (
	"context"
	"encoding/json"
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
	"syscall"
	"time"

	netcode "github.com/kiroeko/astra-wanderer/server"
	"github.com/kiroeko/astra-wanderer/server/backend"
	"github.com/kiroeko/astra-wanderer/server/exploration"
	"github.com/kiroeko/astra-wanderer/server/native"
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
		if len(args) != 0 {
			return errors.New("migrate reads ASTRA_MYSQL_DSN from the environment")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		store, err := backend.OpenStore(ctx, os.Getenv("ASTRA_MYSQL_DSN"))
		if err != nil {
			return err
		}
		defer store.Close()
		if err := store.Migrate(ctx); err != nil {
			return err
		}
		logger.Info("MySQL migrations applied")
		return nil
	case "provision-admin":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		email := flags.String("email", "", "operator email")
		name := flags.String("name", "管理员", "display name")
		if err := flags.Parse(args); err != nil {
			return flagResult(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		store, err := backend.OpenStore(ctx, os.Getenv("ASTRA_MYSQL_DSN"))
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
		return serve(args, logger)
	default:
		return fmt.Errorf("unknown command %q, use serve, migrate, provision-admin, or udp-keygen", command)
	}
}

func flagResult(err error) error {
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return err
}

func serve(args []string, logger *slog.Logger) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	httpBind := flags.String("http", "127.0.0.1:7080", "HTTP bind address")
	udpBind := flags.String("udp", "127.0.0.1:7000", "UDP bind address")
	publicAPI := flags.String("public-api", "", "HTTP origin advertised to clients")
	publicUDP := flags.String("public-udp", "", "UDP endpoint advertised to clients")
	adminOrigin := flags.String("admin-origin", "", "trusted browser origin for the separate operator app")
	nodeID := flags.String("node", "local", "room host identifier")
	cluster := flags.Bool("cluster", false, "enable the shared MySQL room directory")
	clusterLobby := flags.String("cluster-lobby", "", "legacy flag for enabling the shared MySQL room directory")
	directIP := flags.Bool("direct-ip", false, "allow encrypted direct-IP UDP on a trusted LAN")
	udpCA := flags.String("udp-ca", "", "Ed25519 authority key for authenticated UDP")
	mapCatalog := flags.String("exploration-config", "", "path to a version 1 exploration map catalog")
	dll := flags.String("dll", "", "path to astra_native.dll")
	cert := flags.String("tls-cert", "", "HTTP TLS certificate file")
	key := flags.String("tls-key", "", "HTTP TLS key file")
	grace := flags.Duration("drain", 3*time.Second, "time for existing rooms to run during shutdown")
	if err := flags.Parse(args); err != nil {
		return flagResult(err)
	}
	if flags.NArg() != 0 || *grace < 0 || *grace > time.Minute || (*cert == "") != (*key == "") || *directIP && *udpCA != "" {
		return errors.New("invalid serve flags")
	}
	layouts, err := exploration.Load(*mapCatalog)
	if err != nil {
		return fmt.Errorf("load exploration maps: %w", err)
	}
	httpAddr, err := netip.ParseAddrPort(*httpBind)
	if err != nil {
		return fmt.Errorf("parse HTTP bind: %w", err)
	}
	if *cert == "" && !httpAddr.Addr().IsLoopback() {
		return errors.New("provide HTTP TLS credentials for a non-loopback listener")
	}
	udpAddr, err := netip.ParseAddrPort(*udpBind)
	if err != nil {
		return fmt.Errorf("parse UDP bind: %w", err)
	}
	advertisedUDP := udpAddr.Addr()
	if *publicUDP != "" {
		advertised, err := netip.ParseAddrPort(*publicUDP)
		if err != nil || advertised.Port() == 0 || advertised.Addr().IsUnspecified() {
			return errors.New("invalid advertised UDP address")
		}
		advertisedUDP = advertised.Addr()
	} else if udpAddr.Addr().IsUnspecified() {
		return errors.New("set -public-udp when binding UDP to a wildcard address")
	}
	if *publicAPI == "" && httpAddr.Addr().IsUnspecified() {
		return errors.New("set -public-api when binding HTTP to a wildcard address")
	}
	if *udpCA == "" && !*directIP && (!udpAddr.Addr().IsLoopback() || !advertisedUDP.IsLoopback()) {
		return errors.New("provide -udp-ca for public UDP, or explicitly enable -direct-ip on a trusted LAN")
	}
	if *udpCA != "" && !advertisedUDP.IsLoopback() &&
		!strings.HasPrefix(*publicAPI, "https://") && !(*publicAPI == "" && *cert != "") {
		return errors.New("authenticated public UDP requires an HTTPS API origin")
	}

	startup, finishStartup := context.WithTimeout(context.Background(), 10*time.Second)
	defer finishStartup()
	store, err := backend.OpenStore(startup, os.Getenv("ASTRA_MYSQL_DSN"))
	if err != nil {
		return err
	}
	defer store.Close()
	if err := store.CheckSchema(startup); err != nil {
		return err
	}
	if *dll == "" {
		*dll = defaultDLLPath()
	}
	library, err := native.Load(*dll)
	if err != nil {
		return err
	}
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true
	allowDirect := *udpCA == ""
	var authority *backend.UDPAuthority
	var udpIdentity string
	var refreshUDP func() error
	if *udpCA != "" {
		authority, err = backend.LoadUDPAuthority(*udpCA)
		if err != nil {
			return fmt.Errorf("load UDP certificate authority: %w", err)
		}
		udpIdentity = backend.UDPHostIdentity(*nodeID)
		request, err := library.CertificateRequest()
		if err != nil {
			return err
		}
		defer library.ClearCredentials()
		refreshUDP = func() error {
			credentials, err := authority.HostCredentials(request, *nodeID)
			if err != nil {
				return err
			}
			return library.SetCertificate(credentials.Authority, credentials.Certificate)
		}
		if err := refreshUDP(); err != nil {
			return err
		}
	}
	transport, err := library.Listen(*udpBind, config.MaxConnections, allowDirect)
	if err != nil {
		return err
	}
	network, err := netcode.NewServer(transport, config)
	if err != nil {
		return errors.Join(err, transport.Close())
	}
	defer network.Close()
	listener, err := net.Listen("tcp", *httpBind)
	if err != nil {
		return err
	}
	defer listener.Close()
	if *publicUDP == "" {
		*publicUDP = netip.AddrPortFrom(udpAddr.Addr(), transport.Port()).String()
	}
	if *publicAPI == "" {
		scheme := "http://"
		if *cert != "" {
			scheme = "https://"
		}
		*publicAPI = scheme + listener.Addr().String()
	}
	arena := netcode.DefaultRoomConfig()
	arena.MaxPlayers = native.ArenaPlayerCapacity
	rewards := backend.NewRewardQueue()
	admit, checkpoint := backend.PositionProgress("arena")
	modes := []backend.Mode{{Key: "arena", Ranked: true, Labels: []string{"language", "purpose"}, AdmissionData: admit, Checkpoint: checkpoint, Options: netcode.RoomOptions{
		Config: arena, NewWorld: library.NewArena,
		VisibleActor:  func(receiver, other netcode.ActorState) bool { return receiver.Space == other.Space },
		ObserveEvents: rewards.OnDefeat("arena", native.ArenaDefeatedEvent, native.ArenaNPC, 25, backend.ItemStack{Key: "arena-medal", Quantity: 1}),
	}}, backend.FarmMode()}
	for _, layout := range layouts {
		roomConfig := netcode.DefaultRoomConfig()
		roomConfig.MaxPlayers = layout.Capacity
		initial, err := json.Marshal(layout)
		if err != nil {
			return err
		}
		admit, checkpoint := backend.PositionProgress(layout.Key)
		options := netcode.RoomOptions{Config: roomConfig, Initial: initial, NewWorld: library.NewExpedition,
			VisibleActor: native.ExpeditionVisible}
		if layout.Drop != nil {
			options.ObserveEvents = rewards.OnGuardDefeat(native.ArenaDefeatedEvent, *layout.Drop)
		}
		modes = append(modes, backend.Mode{Key: layout.Key, Layout: &layout, AdmissionData: admit, Labels: []string{"language", "purpose"},
			Checkpoint: checkpoint, Options: options})
	}
	rooms, err := backend.NewRooms(network, backend.Node{
		ID: *nodeID, API: *publicAPI, UDP: *publicUDP, DirectIP: allowDirect, UDPIdentity: udpIdentity,
	}, modes)
	if err != nil {
		return err
	}
	if *cluster || *clusterLobby != "" {
		if err := rooms.EnableCluster(startup, store, os.Getenv("ASTRA_CLUSTER_KEY")); err != nil {
			return fmt.Errorf("register room host: %w", err)
		}
		defer func() {
			network.Close()
			cleanup, finish := context.WithTimeout(context.Background(), 3*time.Second)
			defer finish()
			if err := rooms.ReleaseHost(cleanup); err != nil {
				logger.Warn("Room host release delayed", "error", err)
			}
		}()
	}
	var resetSender backend.PasswordResetSender
	if address := os.Getenv("ASTRA_SMTP_ADDRESS"); address != "" {
		resetSender, err = backend.NewSMTPResetSender(address, os.Getenv("ASTRA_SMTP_FROM"),
			os.Getenv("ASTRA_SMTP_USER"), os.Getenv("ASTRA_SMTP_PASSWORD"))
		if err != nil {
			return err
		}
	}
	platforms, err := configuredPlatforms()
	if err != nil {
		return err
	}
	api, err := backend.NewAPI(store, rooms, backend.APIOptions{
		AdminOrigin: *adminOrigin, Logger: logger,
		Templates: []backend.CharacterTemplate{{Key: "vanguard", Name: "海军先锋",
			Initial: json.RawMessage(`{"level":1,"attributes":{"max_health":200,"move_units_per_tick":80,"attack_damage":10,"attack_range":1000}}`)}},
		Rewards: rewards, PasswordReset: resetSender, UDPAuthority: authority, Platforms: platforms,
		Collections: []backend.StorageCollection{
			{Key: "preferences", ClientWritable: true},
			{Key: "profile", PublicRead: true, ClientWritable: true},
			{Key: "progress"},
		},
	})
	if err != nil {
		return err
	}
	server := &http.Server{
		Handler: api, ReadHeaderTimeout: 4 * time.Second, ReadTimeout: 8 * time.Second,
		WriteTimeout: 8 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10,
	}
	logger.Info("Astra ready", "node", *nodeID, "http", *publicAPI, "udp", *publicUDP)
	return supervise(logger, server, listener, *cert, *key, network, rooms, api, *grace, refreshUDP)
}

func configuredPlatforms() ([]backend.PlatformConfig, error) {
	app, key, catalog := os.Getenv("ASTRA_STEAM_APP_ID"), os.Getenv("ASTRA_STEAM_WEB_KEY"), os.Getenv("ASTRA_STEAM_PRODUCTS")
	if app == "" && key == "" && catalog == "" {
		return nil, nil
	}
	steam, err := backend.NewSteamVerifier(app, key)
	if err != nil {
		return nil, errors.New("invalid Steam application configuration")
	}
	config := backend.PlatformConfig{Key: "steam", Verifier: steam}
	if catalog != "" {
		if err := json.Unmarshal([]byte(catalog), &config.Products); err != nil || len(config.Products) == 0 {
			return nil, errors.New("invalid Steam product catalogue")
		}
	}
	return []backend.PlatformConfig{config}, nil
}

func supervise(logger *slog.Logger, server *http.Server, listener net.Listener, cert, key string,
	network *netcode.Server, rooms *backend.Rooms, api *backend.API, grace time.Duration, refreshUDP func() error) error {
	signals, cancelSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancelSignals()
	runCtx, cancel := context.WithCancel(context.Background())
	liveCtx, stopLive := context.WithCancel(runCtx)
	defer stopLive()
	go api.RunLive(liveCtx)
	mailDone := make(chan struct{})
	go func() {
		defer close(mailDone)
		api.RunPasswordRecovery(runCtx)
	}()
	defer func() {
		cancel()
		<-mailDone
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
		case <-signals.Done():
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
			case err := <-networkDone:
				result = errors.Join(result, err)
				networkDone = nil
				draining = false
			case <-api.RewardWake():
				flushRewards()
			case <-reap.C:
				work, done := context.WithTimeout(runCtx, time.Second)
				api.Maintain(work)
				done()
				draining = rooms.LeaseActive() && ctx.Err() == nil
			}
		}
		timer.Stop()
	}
	stopLive()
	result = errors.Join(result, server.Shutdown(ctx))
	cancel()
	if networkDone != nil {
		result = errors.Join(result, <-networkDone)
	}
	settle, finishSettlement := context.WithTimeout(context.Background(), 5*time.Second)
	defer finishSettlement()
	result = errors.Join(result, rooms.Reap(settle), api.FlushRewards(settle))
	if httpDone != nil {
		if err := <-httpDone; !errors.Is(err, http.ErrServerClosed) {
			result = errors.Join(result, err)
		}
	}
	return result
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
