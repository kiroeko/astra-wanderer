//go:build amd64 && (windows || (linux && cgo))

// Package catalog composes this game's configured room modes and character templates.
package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/farm"
	"github.com/kiroeko/astra-wanderer/server/game/native"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// Keep the public configuration names independent of the replay's Go field names.
// Conversion to netcode.RoomConfig checks completeness at compile time.
type RoomSettings struct {
	TicksPerSecond                uint32 `json:"ticks_per_second"`
	MoveIntervalTicks             uint32 `json:"move_interval_ticks"`
	SnapshotIntervalTicks         uint32 `json:"snapshot_interval_ticks"`
	RecordIntervalTicks           uint32 `json:"record_interval_ticks"`
	RecordProjectionIntervalTicks uint32 `json:"record_projection_interval_ticks"`
	MoveTimeoutTicks              uint32 `json:"move_timeout_ticks"`
	ResumeTicks                   uint32 `json:"resume_ticks"`
	RewindTicks                   uint32 `json:"rewind_ticks"`
	MaxActionAgeTicks             uint32 `json:"max_action_age_ticks"`
	MaxActionLeadTicks            uint32 `json:"max_action_lead_ticks"`
	MaxPlayers                    int    `json:"max_players"`
	MaxActors                     int    `json:"max_actors"`
	MaxEventsPerTick              int    `json:"max_events_per_tick"`
	InboxSize                     int    `json:"inbox_size"`
	PeerInboxSize                 int    `json:"peer_inbox_size"`
	ReliableQueueSize             int    `json:"reliable_queue_size"`
	ResultHistorySize             int    `json:"result_history_size"`
	InputQueueSize                int    `json:"input_queue_size"`
	InputsPerTick                 int    `json:"inputs_per_tick"`
	MaxViewExtrapolationTicks     uint32 `json:"max_view_extrapolation_ticks"`
}

type Settings struct {
	EnabledModes        []string            `json:"enabled_modes"`
	PreferFilledRooms   []string            `json:"prefer_filled_rooms,omitempty"`
	CharacterTemplates  []CharacterTemplate `json:"character_templates"`
	Growth              *game.GrowthRules   `json:"growth,omitempty"`
	ArenaVictory        *backend.Payout     `json:"arena_victory"`
	ArenaRecovery       bool                `json:"arena_recovery"`
	ExpeditionRecovery  bool                `json:"expedition_recovery"`
	CombatAttributeView []string            `json:"combat_attribute_view,omitempty"`
}

type CharacterTemplate struct {
	Key               string             `json:"key"`
	Name              string             `json:"name"`
	Initial           json.RawMessage    `json:"initial"`
	ProjectileActions []uint32           `json:"projectile_actions,omitempty"`
	UnlockCost        *backend.ItemStack `json:"unlock_cost,omitempty"`
}

func (g Settings) victory() backend.Payout {
	if g.ArenaVictory != nil {
		return *g.ArenaVictory
	}
	return backend.Payout{Gold: 25, Item: backend.ItemStack{Key: "arena-medal", Quantity: 1}}
}

func (g Settings) templates() ([]backend.CharacterTemplate, map[string][]uint32, game.GrowthRules, error) {
	growth := game.DefaultGrowthRules()
	if g.Growth != nil {
		growth = *g.Growth
	}
	input := g.CharacterTemplates
	if input == nil {
		input = []CharacterTemplate{
			{Key: "vanguard", Name: "海军先锋", Initial: json.RawMessage(
				`{"level":1,"attributes":{"max_health":200,"move_units_per_tick":80,"attack_damage":10,"attack_range":1000}}`)},
			{Key: "farshot", Name: "远射手", ProjectileActions: []uint32{exploration.ChargedArrowAction},
				UnlockCost: &backend.ItemStack{Key: "forest-mark", Quantity: 2}, Initial: json.RawMessage(
					`{"level":1,"attributes":{"max_health":200,"move_units_per_tick":80,"attack_damage":10,"attack_range":1000}}`)},
		}
	}
	if len(input) == 0 {
		return nil, nil, game.GrowthRules{}, errors.New("gameplay.character_templates must offer at least one template")
	}
	seen := make(map[string]bool, len(input))
	templates := make([]backend.CharacterTemplate, 0, len(input))
	projectileActions := make(map[string][]uint32)
	for i, spec := range input {
		t := backend.CharacterTemplate{Key: spec.Key, Name: spec.Name, Initial: spec.Initial, RequiresAcquisition: spec.UnlockCost != nil}
		if err := game.ValidateTemplate(t); err != nil {
			return nil, nil, game.GrowthRules{}, fmt.Errorf("gameplay.character_templates[%d]: %w", i, err)
		}
		if seen[t.Key] {
			return nil, nil, game.GrowthRules{}, fmt.Errorf("gameplay.character_templates[%d]: duplicate key", i)
		}
		seen[t.Key] = true
		templates = append(templates, t)
		if spec.UnlockCost != nil {
			growth.Acquisitions = append(growth.Acquisitions, game.AcquisitionSpec{Template: t, Cost: *spec.UnlockCost})
		}
		if len(spec.ProjectileActions) != 0 {
			actions := slices.Clone(spec.ProjectileActions)
			slices.Sort(actions)
			if err := combat.ValidateProjectileActions(actions); err != nil {
				return nil, nil, game.GrowthRules{}, fmt.Errorf("gameplay.character_templates[%d].projectile_actions: %w", i, err)
			}
			projectileActions[t.Key] = actions
		}
	}
	if len(growth.Acquisitions) == len(templates) {
		return nil, nil, game.GrowthRules{}, errors.New("gameplay.character_templates must offer a starter without an unlock cost")
	}
	if err := growth.Validate(); err != nil {
		return nil, nil, game.GrowthRules{}, fmt.Errorf("gameplay.growth: %w", err)
	}
	return templates, projectileActions, growth, nil
}

func (g Settings) selectModes(all map[string]netcode.RoomConfig, layouts []exploration.Layout) (map[string]netcode.RoomConfig, error) {
	if g.EnabledModes == nil {
		return all, nil
	}
	if len(g.EnabledModes) == 0 {
		return nil, errors.New("gameplay.enabled_modes must select at least one mode")
	}
	selected := make(map[string]netcode.RoomConfig, len(g.EnabledModes))
	for _, key := range g.EnabledModes {
		cfg, known := all[key]
		if _, duplicate := selected[key]; duplicate || !known {
			return nil, fmt.Errorf("gameplay.enabled_modes: unknown or duplicate mode %q", key)
		}
		selected[key] = cfg
	}
	for _, layout := range layouts {
		if _, enabled := selected[layout.Key]; !enabled {
			continue
		}
		if _, enabled := selected[layout.Parent]; layout.Parent != "" && !enabled {
			return nil, fmt.Errorf("gameplay.enabled_modes: %q requires parent map %q", layout.Key, layout.Parent)
		}
		for _, portal := range layout.Portals {
			if _, enabled := selected[portal.Destination]; !enabled {
				return nil, fmt.Errorf("gameplay.enabled_modes: portal %q in %q requires destination %q", portal.Key, layout.Key, portal.Destination)
			}
		}
	}
	return selected, nil
}

func (g Settings) roomConfigs(layouts []exploration.Layout, defaults RoomSettings, overrides map[string]json.RawMessage,
	properties map[string][]string, stringProperties map[string]map[string][]string, confirmationSeconds map[string]int,
	waitStages map[string][]backend.MatchWaitStage) (map[string]netcode.RoomConfig, error) {
	type bounds struct {
		defaultPlayers, maxPlayers, npcReserve int
		layout                                 *exploration.Layout
	}
	modes := map[string]bounds{
		"arena":   {defaultPlayers: native.ArenaPlayerCapacity, maxPlayers: native.ArenaPlayerCapacity, npcReserve: 1},
		farm.Mode: {defaultPlayers: netcode.MaxRoomPlayers, maxPlayers: netcode.MaxRoomPlayers},
	}
	for _, layout := range layouts {
		if _, exists := modes[layout.Key]; exists {
			return nil, fmt.Errorf("duplicate or reserved mode %q", layout.Key)
		}
		modes[layout.Key] = bounds{layout.Capacity, netcode.MaxRoomPlayers, layout.MinimumGuardSlots(), &layout}
	}
	for key := range overrides {
		if _, ok := modes[key]; !ok {
			return nil, fmt.Errorf("modes: unknown mode %q", key)
		}
	}
	for key := range properties {
		if _, ok := modes[key]; !ok {
			return nil, fmt.Errorf("matchmaking_properties: unknown mode %q", key)
		}
	}
	for key, rules := range stringProperties {
		if _, ok := modes[key]; !ok {
			return nil, fmt.Errorf("matchmaking_string_properties: unknown mode %q", key)
		}
		if err := backend.ValidateMatchStringProperties(rules); err != nil {
			return nil, fmt.Errorf("matchmaking_string_properties: mode %q: %w", key, err)
		}
	}
	for key, seconds := range confirmationSeconds {
		if _, ok := modes[key]; !ok {
			return nil, fmt.Errorf("matchmaking_confirmation_seconds: unknown mode %q", key)
		}
		if seconds < 0 || seconds > 120 {
			return nil, fmt.Errorf("matchmaking_confirmation_seconds: mode %q requires 0–120 seconds", key)
		}
	}
	for key := range waitStages {
		if _, ok := modes[key]; !ok {
			return nil, fmt.Errorf("matchmaking_wait_stages: unknown mode %q", key)
		}
	}
	result := make(map[string]netcode.RoomConfig, len(modes))
	for key, limit := range modes {
		cfg := defaults
		cfg.MaxPlayers = min(cfg.MaxPlayers, limit.defaultPlayers)
		if raw, ok := overrides[key]; ok {
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&cfg); err != nil {
				return nil, fmt.Errorf("mode %s: %w", key, err)
			}
		}
		if cfg.MaxPlayers < 1 || cfg.MaxPlayers > limit.maxPlayers {
			return nil, fmt.Errorf("modes.%s.max_players must be in [1, %d]", key, limit.maxPlayers)
		}
		if cfg.MaxActors < cfg.MaxPlayers+limit.npcReserve {
			return nil, fmt.Errorf("modes.%s.max_actors must cover %d player seats and %d NPC slots", key, cfg.MaxPlayers, limit.npcReserve)
		}
		if limit.layout != nil && cfg.MaxEventsPerTick > 0 {
			budget, err := native.ExpeditionEventBudget(cfg.MaxPlayers, cfg.MaxActors, limit.layout)
			if err != nil {
				return nil, fmt.Errorf("mode %s: %w", key, err)
			}
			cfg.MaxEventsPerTick = max(cfg.MaxEventsPerTick, budget)
		}
		room := netcode.RoomConfig(cfg)
		if err := room.Validate(); err != nil {
			return nil, fmt.Errorf("mode %s: %w", key, err)
		}
		if err := backend.ValidateMatchWaitStages(waitStages[key], room.MaxPlayers); err != nil {
			return nil, fmt.Errorf("matchmaking_wait_stages.%s: %w", key, err)
		}
		result[key] = room
	}
	return g.selectModes(result, layouts)
}
