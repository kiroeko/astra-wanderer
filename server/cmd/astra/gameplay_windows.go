//go:build windows && amd64

package main

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/kiroeko/astra-wanderer/server/backend"
	"github.com/kiroeko/astra-wanderer/server/gameplay/exploration"
	"github.com/kiroeko/astra-wanderer/server/netcode"
)

type gameplaySettings struct {
	EnabledModes       []string               `json:"enabled_modes"`
	CharacterTemplates []characterTemplate    `json:"character_templates"`
	ArenaVictory       *backend.VictoryPayout `json:"arena_victory"`
}

type characterTemplate struct {
	Key     string          `json:"key"`
	Name    string          `json:"name"`
	Initial json.RawMessage `json:"initial"`
}

func (g gameplaySettings) victory() backend.VictoryPayout {
	if g.ArenaVictory != nil {
		return *g.ArenaVictory
	}
	return backend.VictoryPayout{Gold: 25, Item: backend.ItemStack{Key: "arena-medal", Quantity: 1}}
}

func (g gameplaySettings) templates() ([]backend.CharacterTemplate, error) {
	input := g.CharacterTemplates
	if input == nil {
		input = []characterTemplate{{Key: "vanguard", Name: "海军先锋", Initial: json.RawMessage(
			`{"level":1,"attributes":{"max_health":200,"move_units_per_tick":80,"attack_damage":10,"attack_range":1000}}`)}}
	}
	if len(input) == 0 {
		return nil, errors.New("gameplay.character_templates must offer at least one template")
	}
	seen := make(map[string]bool, len(input))
	templates := make([]backend.CharacterTemplate, 0, len(input))
	for i, spec := range input {
		t := backend.CharacterTemplate{Key: spec.Key, Name: spec.Name, Initial: spec.Initial}
		if err := t.ValidateGameplay(); err != nil {
			return nil, fmt.Errorf("gameplay.character_templates[%d]: %w", i, err)
		}
		if seen[t.Key] {
			return nil, fmt.Errorf("gameplay.character_templates[%d]: duplicate key", i)
		}
		seen[t.Key] = true
		templates = append(templates, t)
	}
	return templates, nil
}

func (g gameplaySettings) selectModes(all map[string]netcode.RoomConfig, layouts []exploration.Layout) (map[string]netcode.RoomConfig, error) {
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
