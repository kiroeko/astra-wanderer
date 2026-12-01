//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"encoding/json"
	"io"
	"net"
	"slices"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// Use the same resolution rules as serve. Only operator-visible fields are
// written: a full DSN or the settings struct can contain credentials.
func checkConfig(args []string, output io.Writer) error {
	settings, err := loadServeSettings(args)
	if err != nil {
		return flagResult(err)
	}
	if _, err := settings.Host.checkedBindings(); err != nil {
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
	db, err := settings.Database.connection()
	if err != nil {
		return err
	}
	redis, err := settings.Redis.client(settings.Host.Cluster)
	if err != nil {
		return err
	}
	if redis != nil {
		defer redis.Close()
	}
	publicDirectory := "memory"
	if settings.Host.Cluster {
		publicDirectory = "postgresql"
	}
	if settings.Redis.PublicRoomDirectory {
		publicDirectory = "redis"
	}
	type roomRates struct {
		SimulationHz                  uint32                   `json:"simulation_hz"`
		MoveHz                        float64                  `json:"move_hz"`
		SnapshotHz                    float64                  `json:"snapshot_hz"`
		RecordIntervalTicks           uint32                   `json:"record_interval_ticks"`
		RecordHz                      float64                  `json:"record_hz"`
		RecordProjectionIntervalTicks uint32                   `json:"record_projection_interval_ticks"`
		RecordProjectionHz            float64                  `json:"record_projection_hz"`
		MaxPlayers                    int                      `json:"max_players"`
		MatchmakingWaitStages         []backend.MatchWaitStage `json:"matchmaking_wait_stages,omitempty"`
		PreferFilledRooms             bool                     `json:"prefer_filled_rooms"`
	}
	roomConfigs := settings.catalog.RoomConfigs()
	modes := make(map[string]roomRates, len(roomConfigs))
	for key, room := range roomConfigs {
		rate := roomRates{SimulationHz: room.TicksPerSecond,
			MoveHz:              float64(room.TicksPerSecond) / float64(room.MoveIntervalTicks),
			SnapshotHz:          float64(room.TicksPerSecond) / float64(room.SnapshotIntervalTicks),
			RecordIntervalTicks: room.RecordIntervalTicks, RecordProjectionIntervalTicks: room.RecordProjectionIntervalTicks,
			MaxPlayers: room.MaxPlayers, MatchmakingWaitStages: settings.MatchmakingWaitStages[key],
			PreferFilledRooms: slices.Contains(settings.Gameplay.PreferFilledRooms, key)}
		if room.RecordIntervalTicks != 0 {
			rate.RecordHz = float64(room.TicksPerSecond) / float64(room.RecordIntervalTicks)
		}
		if interval := room.EffectiveRecordProjectionIntervalTicks(); interval != 0 {
			rate.RecordProjectionHz = float64(room.TicksPerSecond) / float64(interval)
		}
		modes[key] = rate
	}
	pool := settings.Database.Pool.effective()
	summary := map[string]any{
		"config_file": settings.source, "node": settings.Host.Node, "role": settings.Host.Role, "http": settings.Host.HTTP,
		"database": map[string]any{
			"address": net.JoinHostPort(db.Host, strconv.Itoa(int(db.Port))), "name": db.Database, "user": db.User,
			"pool": map[string]any{
				"max_open_connections": pool.MaxOpenConnections, "max_idle_connections": pool.MaxIdleConnections,
				"max_idle_time": pool.MaxIdleTime.String(), "max_lifetime": pool.MaxLifetime.String(),
			},
		},
		"modes": modes, "character_templates": settings.catalog.Templates().Public(), "cluster_enabled": settings.Host.Cluster,
		"player_start": settings.catalog.PlayerStart().Definition(),
		"smtp_enabled": services.resetSender != nil, "steam_enabled": len(services.platforms) > 0,
		"email_verification_enabled":      services.verifyEmailSender != nil,
		"operator_mfa_configured":         services.operatorMFA != nil,
		"cpu_profiling_enabled":           settings.Host.CPUProfiling,
		"metrics_scrape_token_configured": settings.Metrics.ScrapeToken != "",
		"redis_configured":                redis != nil,
		"public_room_directory":           publicDirectory,
		"realtime": map[string]any{"protocol_version": netcode.ProtocolVersion, "release": settings.Host.Release,
			"mode_fingerprints": settings.roomFingerprints},
	}
	if verifiedRelease != nil {
		summary["verified_release"] = verifiedRelease
	}
	if len(services.platforms) != 0 {
		steam := services.platforms[0]
		commerce := map[string]any{"sandbox": settings.Steam.Sandbox, "refunds": steam.RefundRequester != nil, "subscriptions": len(steam.Subscriptions),
			"reconciliation_interval": steam.Report.PollInterval.String()}
		if !steam.Report.StartAt.IsZero() {
			commerce["reconciliation_from"] = steam.Report.StartAt.UTC()
		}
		summary["steam_commerce"] = commerce
	}
	if settings.Host.Role.AllowsRooms() {
		network := settings.Network.config()
		summary["udp"] = settings.Host.UDP
		summary["effect_journal"] = settings.Host.effectJournalPath()
		summary["effect_journal_max_pending"] = settings.Host.EffectJournalMaxPending
		summary["host_placement"] = settings.Host.Placement
		summary["receive_quota"] = network.ReceiveQuota
		summary["send_budget"] = network.SendBudget
		summary["split_reliable_lanes"] = network.SplitReliableLanes
		summary["combat_trace_enabled"] = settings.Host.CombatTraceFile != ""
	}
	if payout := settings.catalog.ArenaVictory(); payout != nil {
		summary["arena_victory"] = payout
	}
	encoder := json.NewEncoder(output)
	encoder.SetIndent("", "  ")
	return encoder.Encode(summary)
}
