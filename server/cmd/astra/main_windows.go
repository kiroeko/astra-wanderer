//go:build windows && amd64

// Command astra runs the MySQL-backed service and its UDP room host.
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
	"syscall"
	"time"

	"github.com/kiroeko/astra-wanderer/server/backend"
	"github.com/kiroeko/astra-wanderer/server/gameplay/exploration"
	"github.com/kiroeko/astra-wanderer/server/internal/outbox"
	"github.com/kiroeko/astra-wanderer/server/native"
	"github.com/kiroeko/astra-wanderer/server/netcode"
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
		logger.Info("MySQL migrations applied")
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
		return serve(args, logger)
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

func serve(args []string, logger *slog.Logger) error {
	settings, err := loadServeSettings(args)
	if err != nil {
		return flagResult(err)
	}
	host := &settings.Host
	udpAddr, err := host.checkedBindings()
	if err != nil {
		return err
	}
	layouts, err := exploration.Load(host.ExplorationConfig)
	if err != nil {
		return fmt.Errorf("load exploration maps: %w", err)
	}
	roomConfigs, err := settings.modeConfigs(layouts)
	if err != nil {
		return err
	}
	services, err := settings.externalServices(os.LookupEnv)
	if err != nil {
		return err
	}

	startup, finishStartup := context.WithTimeout(context.Background(), 10*time.Second)
	defer finishStartup()
	store, err := settings.Database.openStore(startup)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := store.CheckSchema(startup); err != nil {
		return err
	}
	if host.DLL == "" {
		host.DLL = defaultDLLPath()
	}
	library, err := native.Load(host.DLL)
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
		request, err := library.CertificateRequest()
		if err != nil {
			return err
		}
		defer library.ClearCredentials()
		refreshUDP = func() error {
			credentials, err := authority.HostCredentials(request, host.Node)
			if err != nil {
				return err
			}
			return library.SetCertificate(credentials.Authority, credentials.Certificate)
		}
		if err := refreshUDP(); err != nil {
			return err
		}
	}
	transport, err := library.Listen(host.UDP, config.MaxConnections, allowDirect)
	if err != nil {
		return err
	}
	network, err := netcode.NewServer(transport, config)
	if err != nil {
		return errors.Join(err, transport.Close())
	}
	defer network.Close()
	listener, err := net.Listen("tcp", host.HTTP)
	if err != nil {
		return err
	}
	defer listener.Close()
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
	effects, err := outbox.Open(host.effectJournalPath(), map[string]outbox.Handler{
		backend.GuardDropKind: store.PersistGuardDrops,
	}, time.Duration(host.RewardCommitTimeout), host.EffectJournalMaxPending,
		outbox.BatchDelivery{Kind: backend.GuardDropKind, Handle: store.PersistGuardDropBatch})
	if err != nil {
		return fmt.Errorf("open durable effect journal: %w", err)
	}
	defer func() {
		if err := effects.Close(); err != nil {
			logger.Error("Close effect journal", "error", err)
		}
	}()
	var modes []backend.Mode
	if _, enabled := roomConfigs["arena"]; enabled {
		admit, checkpoint := backend.PositionProgress("arena")
		payout := settings.Gameplay.victory()
		modes = append(modes, backend.Mode{Key: "arena", Ranked: true, Labels: []string{"language", "purpose"}, AdmissionData: admit, Checkpoint: checkpoint, Options: netcode.RoomOptions{
			NewWorld: library.NewArena, Ruleset: native.ArenaRuleset,
			VisibleActor: func(receiver, other netcode.ActorState) bool { return receiver.Space == other.Space },
			CommitEvents: rewards.OnDefeat("arena", native.ArenaDefeatedEvent, native.ArenaNPC, payout.Gold, payout.Item),
		}})
	}
	if _, enabled := roomConfigs["farm"]; enabled {
		modes = append(modes, backend.FarmMode())
	}
	for _, layout := range layouts {
		roomConfig, enabled := roomConfigs[layout.Key]
		if !enabled {
			continue
		}
		layout.Capacity = roomConfig.MaxPlayers
		initial, err := layout.RoomInitial()
		if err != nil {
			return err
		}
		admit, checkpoint := backend.PositionProgress(layout.Key)
		options := netcode.RoomOptions{Initial: initial, NewWorld: library.NewExpedition, Ruleset: native.ExpeditionRuleset}
		if layout.Drop != nil {
			options.CommitEvents = backend.GuardDropCommitter(effects.Submit, native.ArenaDefeatedEvent, *layout.Drop, layout.Key)
		}
		modes = append(modes, backend.Mode{Key: layout.Key, Layout: &layout, AdmissionData: admit, Labels: []string{"language", "purpose"},
			Checkpoint: checkpoint, Options: options})
	}
	if host.RecordDirectory != "" {
		if err := os.MkdirAll(host.RecordDirectory, 0700); err != nil {
			return fmt.Errorf("create replay directory: %w", err)
		}
	}
	for i := range modes {
		mode := &modes[i]
		mode.Options.Config = roomConfigs[mode.Key]
		if host.RecordDirectory != "" {
			mode.Options.RecordDirectory = host.RecordDirectory
			mode.Options.RecordQueueSize = 64
		}
		if props, ok := settings.MatchmakingProperties[mode.Key]; ok {
			mode.NumericProperties = props
		} else if mode.Key == "arena" || mode.Layout != nil {
			mode.NumericProperties = []string{"pace", "rating"}
		}
	}
	rooms, err := backend.NewRooms(network, backend.Node{
		ID: host.Node, API: host.PublicAPI, UDP: host.PublicUDP, DirectIP: allowDirect, UDPIdentity: udpIdentity,
	}, modes)
	if err != nil {
		return err
	}
	if host.Cluster {
		if err := rooms.EnableCluster(startup, store, services.clusterKey); err != nil {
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
	templates, err := settings.Gameplay.templates()
	if err != nil {
		return err
	}
	api, err := backend.NewAPI(store, rooms, backend.APIOptions{
		AdminOrigin: host.AdminOrigin, Logger: logger,
		Templates: templates,
		Rewards:   rewards, EffectStats: effects.Stats, PasswordReset: services.resetSender, UDPAuthority: authority, Platforms: services.platforms,
		Collections: []backend.StorageCollection{
			{Key: "preferences", ClientWritable: true, Indexes: settings.StorageIndexes["preferences"]},
			{Key: "profile", PublicRead: true, ClientWritable: true, Indexes: settings.StorageIndexes["profile"]},
			{Key: "progress", Indexes: settings.StorageIndexes["progress"]},
		},
	})
	if err != nil {
		return err
	}
	server := &http.Server{
		Handler: api, ReadHeaderTimeout: 4 * time.Second, ReadTimeout: 8 * time.Second,
		WriteTimeout: 8 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10,
	}
	logger.Info("Astra ready", "node", host.Node, "http", host.PublicAPI, "udp", host.PublicUDP)
	return supervise(logger, server, listener, host.TLSCert, host.TLSKey, network, rooms, api, time.Duration(host.Drain), refreshUDP)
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
