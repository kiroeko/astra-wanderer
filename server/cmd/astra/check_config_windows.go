//go:build windows && amd64

package main

import (
	"encoding/json"
	"io"
	"net"
	"os"
	"strconv"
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
	services, err := settings.externalServices(os.LookupEnv)
	if err != nil {
		return err
	}
	db, err := settings.Database.connection(os.LookupEnv)
	if err != nil {
		return err
	}
	redis, err := settings.Redis.client(os.LookupEnv)
	if err != nil {
		return err
	}
	if redis != nil {
		defer redis.Close()
	}
	type roomRates struct {
		SimulationHz uint32  `json:"simulation_hz"`
		MoveHz       float64 `json:"move_hz"`
		SnapshotHz   float64 `json:"snapshot_hz"`
		MaxPlayers   int     `json:"max_players"`
	}
	modes := make(map[string]roomRates, len(settings.catalog.Configs))
	for key, room := range settings.catalog.Configs {
		modes[key] = roomRates{room.TicksPerSecond, float64(room.TicksPerSecond) / float64(room.MoveIntervalTicks),
			float64(room.TicksPerSecond) / float64(room.SnapshotIntervalTicks), room.MaxPlayers}
	}
	summary := map[string]any{
		"config_file": settings.source, "node": settings.Host.Node, "role": settings.Host.Role, "http": settings.Host.HTTP,
		"database": map[string]string{"address": net.JoinHostPort(db.Host, strconv.Itoa(int(db.Port))), "name": db.Database, "user": db.User},
		"modes":    modes, "character_templates": settings.catalog.Templates, "cluster_enabled": settings.Host.Cluster,
		"smtp_enabled": services.resetSender != nil, "steam_enabled": len(services.platforms) > 0,
		"operator_mfa_configured": services.operatorMFA != nil,
		"redis_configured":        redis != nil,
	}
	if settings.Host.Role.AllowsRooms() {
		summary["udp"] = settings.Host.UDP
		summary["effect_journal"] = settings.Host.effectJournalPath()
		summary["effect_journal_max_pending"] = settings.Host.EffectJournalMaxPending
		summary["host_placement"] = settings.Host.Placement
		summary["receive_quota"] = settings.Network.ReceiveQuota
	}
	if payout := settings.catalog.ArenaVictory; payout != nil {
		summary["arena_victory"] = payout
	}
	encoder := json.NewEncoder(output)
	encoder.SetIndent("", "  ")
	return encoder.Encode(summary)
}
