//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

// Package catalog composes this game's configured room modes and character templates.
package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/native"
	"github.com/kiroeko/astra-wanderer/server/game/objectives"
	"github.com/kiroeko/astra-wanderer/server/game/profile"
	"github.com/kiroeko/astra-wanderer/server/game/progression"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/game/shop"
	"github.com/kiroeko/astra-wanderer/server/game/stamina"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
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
	EnabledModes        []string                      `json:"enabled_modes"`
	SpecialRoomModes    []string                      `json:"special_room_modes,omitempty"`
	Activities          map[string]game.ActivityRule  `json:"activities,omitempty"`
	PreferFilledRooms   []string                      `json:"prefer_filled_rooms,omitempty"`
	CharacterTemplates  []CharacterTemplate           `json:"character_templates"`
	StartingCharacter   string                        `json:"starting_character,omitempty"`
	StartingWorld       string                        `json:"starting_world,omitempty"`
	Quests              []quests.Definition           `json:"quests,omitempty"`
	Objectives          []objectives.Definition       `json:"objectives,omitempty"`
	PlayerProgression   *progression.Rules            `json:"player_progression,omitempty"`
	Stamina             *stamina.Rules                `json:"stamina,omitempty"`
	Profiles            *profile.Rules                `json:"profiles,omitempty"`
	Inventory           *assets.InventoryRules        `json:"inventory,omitempty"`
	Food                *game.FoodRules               `json:"food,omitempty"`
	Shop                []shop.Offer                  `json:"shop,omitempty"`
	WorldCombat         *exploration.EncounterScaling `json:"world_combat,omitempty"`
	Worlds              map[string]game.WorldPolicy   `json:"worlds,omitempty"`
	Growth              *game.GrowthRules             `json:"growth,omitempty"`
	ArenaVictory        *backend.Payout               `json:"arena_victory"`
	ArenaRecovery       bool                          `json:"arena_recovery"`
	ExpeditionRecovery  bool                          `json:"expedition_recovery"`
	CombatAttributeView []string                      `json:"combat_attribute_view,omitempty"`
}

type CharacterTemplate = roles.TemplateSpec

func (g Settings) victory() backend.Payout {
	if g.ArenaVictory != nil {
		return *g.ArenaVictory
	}
	return backend.Payout{Gold: 25, Item: backend.ItemStack{Key: "arena-medal", Quantity: 1}}
}

func (g Settings) templates() (roles.TemplateCatalog, game.GrowthRules, error) {
	growth, err := game.ResolveGrowthRules(g.Growth)
	if err != nil {
		return roles.TemplateCatalog{}, game.GrowthRules{}, fmt.Errorf("gameplay.growth: %w", err)
	}
	input := g.CharacterTemplates
	if input == nil {
		initial, err := json.Marshal(struct {
			Level      int                      `json:"level"`
			Attributes combat.FighterAttributes `json:"attributes"`
		}{Level: 1, Attributes: (combat.FighterAttributes{}).Effective()})
		if err != nil {
			return roles.TemplateCatalog{}, game.GrowthRules{}, err
		}
		input = []CharacterTemplate{
			{Key: "vanguard", Name: "海军先锋", Rarity: 4, Element: "ice", Path: "vanguard", Initial: initial},
			{Key: "farshot", Name: "远射手", Rarity: 5, Element: "wind", Path: "ranger", ProjectileActions: []uint32{exploration.ChargedArrowAction},
				UnlockCost: &backend.ItemStack{Key: "forest-mark", Quantity: 2}, Initial: initial},
		}
	}
	templates, err := roles.NewTemplateCatalog(input)
	if err != nil {
		return roles.TemplateCatalog{}, game.GrowthRules{}, fmt.Errorf("gameplay.character_templates: %w", err)
	}
	if err := templates.ValidateAcquisitionRewards(growth.DuplicateOverflow); err != nil {
		return roles.TemplateCatalog{}, game.GrowthRules{}, fmt.Errorf("gameplay.character_templates: %w", err)
	}
	return templates, growth, nil
}

func (g Settings) selectModes(all map[string]netcode.RoomConfig, declarations []modeDeclaration) (map[string]netcode.RoomConfig, error) {
	if g.EnabledModes == nil {
		selected := maps.Clone(all)
		for _, declaration := range declarations {
			if declaration.layout != nil && declaration.layout.Home {
				delete(selected, declaration.key)
			}
		}
		return selected, nil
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
	for _, declaration := range declarations {
		layout := declaration.layout
		if layout == nil {
			continue
		}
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

func (g Settings) roomConfigs(declarations []modeDeclaration, defaults RoomSettings, overrides map[string]json.RawMessage,
	properties map[string][]string, stringProperties map[string]map[string][]string, confirmationSeconds map[string]int,
	waitStages map[string][]backend.MatchWaitStage) (map[string]netcode.RoomConfig, error) {
	modes := make(map[string]modeDeclaration, len(declarations))
	for _, mode := range declarations {
		modes[mode.key] = mode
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
	for _, mode := range declarations {
		key := mode.key
		limit := mode.rules.capacity(mode.layout)
		cfg := defaults
		cfg.MaxPlayers = min(cfg.MaxPlayers, limit.defaultPlayers)
		if raw, ok := overrides[key]; ok {
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&cfg); err != nil {
				return nil, fmt.Errorf("mode %s: %w", key, err)
			}
		}
		if mode.layout != nil && mode.layout.Dungeon != nil && mode.dungeon == nil {
			cfg.MaxPlayers = 1
		}
		if cfg.MaxPlayers < 1 || cfg.MaxPlayers > limit.maxPlayers {
			return nil, fmt.Errorf("modes.%s.max_players must be in [1, %d]", key, limit.maxPlayers)
		}
		bodies := cfg.MaxPlayers
		if mode.rules.id == native.ExpeditionRuleset {
			bodies = native.ExpeditionFormationBodies(cfg.MaxPlayers)
		} else if mode.rules.id == native.SpatialExpeditionRuleset {
			bodies = native.SpatialExpeditionBodies(cfg.MaxPlayers, mode.layout)
		}
		if cfg.MaxActors < bodies+limit.npcReserve {
			return nil, fmt.Errorf("modes.%s.max_actors must cover %d player bodies and %d NPC slots", key, bodies, limit.npcReserve)
		}
		if mode.rules.eventBudget != nil && cfg.MaxEventsPerTick > 0 {
			budget, err := mode.rules.eventBudget(cfg.MaxPlayers, cfg.MaxActors, mode.layout)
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
	return g.selectModes(result, declarations)
}
