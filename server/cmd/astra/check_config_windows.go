//go:build windows && amd64

package main

import (
	"encoding/json"
	"io"
	"os"

	"github.com/kiroeko/astra-wanderer/server/gameplay/exploration"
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
	layouts, err := exploration.Load(settings.Host.ExplorationConfig)
	if err != nil {
		return err
	}
	configs, err := settings.modeConfigs(layouts)
	if err != nil {
		return err
	}
	for _, layout := range layouts {
		if room, enabled := configs[layout.Key]; enabled {
			layout.Capacity = room.MaxPlayers
			if _, err := layout.RoomInitial(); err != nil {
				return err
			}
		}
	}
	services, err := settings.externalServices(os.LookupEnv)
	if err != nil {
		return err
	}
	db, err := settings.Database.connection(os.LookupEnv)
	if err != nil {
		return err
	}
	templates, err := settings.Gameplay.templates()
	if err != nil {
		return err
	}
	type roomRates struct {
		SimulationHz uint32  `json:"simulation_hz"`
		MoveHz       float64 `json:"move_hz"`
		SnapshotHz   float64 `json:"snapshot_hz"`
		MaxPlayers   int     `json:"max_players"`
	}
	modes := make(map[string]roomRates, len(configs))
	for key, room := range configs {
		modes[key] = roomRates{room.TicksPerSecond, float64(room.TicksPerSecond) / float64(room.MoveIntervalTicks),
			float64(room.TicksPerSecond) / float64(room.SnapshotIntervalTicks), room.MaxPlayers}
	}
	summary := map[string]any{
		"config_file": settings.source, "node": settings.Host.Node, "http": settings.Host.HTTP, "udp": settings.Host.UDP,
		"effect_journal": settings.Host.effectJournalPath(), "effect_journal_max_pending": settings.Host.EffectJournalMaxPending,
		"database": map[string]string{"address": db.Addr, "name": db.DBName, "user": db.User},
		"modes":    modes, "character_templates": templates, "cluster_enabled": settings.Host.Cluster,
		"smtp_enabled": services.resetSender != nil, "steam_enabled": len(services.platforms) > 0,
	}
	if _, enabled := configs["arena"]; enabled {
		summary["arena_victory"] = settings.Gameplay.victory()
	}
	encoder := json.NewEncoder(output)
	encoder.SetIndent("", "  ")
	return encoder.Encode(summary)
}
