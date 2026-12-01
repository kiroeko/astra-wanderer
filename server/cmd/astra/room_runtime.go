//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/native"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
)

const protectionDeniedAnalytics = "movement.protected_region_denied"

type roomRuntime struct {
	network     *netcode.Server
	actionTrace *netcode.ActionTrace
	rewards     *backend.RewardQueue
	effects     *outbox.Journal
	analytics   *backend.RoomAnalytics
	authority   *backend.UDPAuthority
	udpBind     netip.AddrPort
	identity    string
	directIP    bool
	refreshUDP  func() error
	clearUDP    func() error
}

func (r *roomRuntime) open(settings *serveSettings, address netip.AddrPort, store *backend.Store, service *game.Service) ([]backend.Mode, error) {
	host := &settings.Host
	dll := host.nativeLibraryPath()
	library, err := native.Load(dll)
	if err != nil {
		return nil, err
	}
	sockets, err := gns.Load(dll)
	if err != nil {
		return nil, err
	}
	r.directIP = host.UDPCA == ""
	if host.UDPCA != "" {
		r.authority, err = backend.LoadUDPAuthority(host.UDPCA)
		if err != nil {
			return nil, fmt.Errorf("load UDP certificate authority: %w", err)
		}
		r.identity = backend.UDPHostIdentity(host.Node)
		request, err := sockets.CertificateRequest()
		if err != nil {
			return nil, err
		}
		r.clearUDP = sockets.ClearCredentials
		r.refreshUDP = func() error {
			credentials, err := r.authority.HostCredentials(request, host.Node)
			if err != nil {
				return err
			}
			return sockets.SetCertificate(credentials.Authority, credentials.Certificate)
		}
		if err := r.refreshUDP(); err != nil {
			return nil, err
		}
	}
	config := settings.Network.config()
	if host.CombatTraceFile != "" {
		r.actionTrace, err = netcode.OpenActionTrace(host.CombatTraceFile, host.Node)
		if err != nil {
			return nil, fmt.Errorf("open combat trace: %w", err)
		}
		config.ActionTrace = r.actionTrace
	}
	transport, err := sockets.Listen(host.UDP, config.MaxConnections, r.directIP)
	if err != nil {
		return nil, err
	}
	r.network, err = netcode.NewServer(transport, config)
	if err != nil {
		return nil, errors.Join(err, transport.Close())
	}
	r.udpBind = netip.AddrPortFrom(address.Addr(), transport.Port())
	if host.PublicUDP == "" {
		host.PublicUDP = r.udpBind.String()
	}

	r.rewards = backend.NewRewardQueue(store, time.Duration(host.RewardCommitTimeout))
	r.effects, err = outbox.Open(host.effectJournalPath(), map[string]outbox.Handler{
		game.GuardDropKind:                       service.PersistGuardDrops,
		game.DungeonClearKind:                    service.PersistDungeonClear,
		game.PersonalExpeditionResultKind:        service.PersistPersonalExpeditionResult,
		game.PersonalExpeditionOrderedResultKind: service.PersistPersonalExpeditionResult,
	}, time.Duration(host.RewardCommitTimeout), host.EffectJournalMaxPending,
		outbox.BatchDelivery{Kind: game.GuardDropKind, Handle: service.PersistGuardDropBatch})
	if err != nil {
		return nil, fmt.Errorf("open durable effect journal: %w", err)
	}
	modes := settings.catalog.Modes(library, r.rewards, r.effects)
	for i := range modes {
		mode := &modes[i]
		if slices.Contains(mode.Options.SignalNames, combat.DungeonRetrySignal) {
			commit := mode.Options.CommitEvents
			mode.Options.CommitEvents = func(ctx context.Context, batch netcode.RoomEvents) error {
				if err := service.CommitDungeonRetry(ctx, batch); err != nil {
					return err
				}
				return commit(ctx, batch)
			}
		}
	}
	r.analytics, err = backend.OpenRoomAnalytics(store, host.effectJournalPath()+".analytics", host.Node, nil)
	if err != nil {
		slog.Warn("Room analytics journal unavailable", "error", err)
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		registerErr := store.RegisterAnalyticsKinds(ctx, []string{protectionDeniedAnalytics})
		cancel()
		if registerErr != nil {
			slog.Warn("Movement analytics registration failed", "error", registerErr)
		}
		for i := range modes {
			mode := &modes[i]
			mode.Options.ObserveSeats = r.analytics.SeatObserver(mode.Key)
			if registerErr == nil && mode.Options.Ruleset == native.SpatialExpeditionRuleset {
				mode.Options.ObserveEvents = r.analytics.EventObserver(mode.Key, native.SpatialProtectionDeniedEvent, protectionDeniedAnalytics)
			}
		}
	}
	if host.RecordDirectory != "" {
		if err := os.MkdirAll(host.RecordDirectory, 0700); err != nil {
			return nil, fmt.Errorf("create replay directory: %w", err)
		}
		for i := range modes {
			modes[i].Options.RecordDirectory = host.RecordDirectory
			modes[i].Options.RecordQueueSize = 64
		}
	}
	return modes, nil
}

func (r *roomRuntime) closeServices() error {
	err := r.actionTrace.Close()
	r.actionTrace = nil
	if r.analytics != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		if err := r.analytics.Close(ctx); err != nil {
			slog.Warn("Room analytics close incomplete", "error", err)
		}
		cancel()
		r.analytics = nil
	}
	if r.effects != nil {
		err = errors.Join(err, r.effects.Close())
		r.effects = nil
	}
	if r.clearUDP != nil {
		err = errors.Join(err, r.clearUDP())
		r.clearUDP = nil
	}
	return err
}
