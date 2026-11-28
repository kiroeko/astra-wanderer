//go:build windows && amd64

package main

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/backend"
	"github.com/kiroeko/astra-wanderer/server/gameplay/combat"
	"github.com/kiroeko/astra-wanderer/server/gameplay/exploration"
)

func TestGameplayRuleSelectionAndFullCharacterSave(t *testing.T) {
	const initial = `{"level":3,"attributes":{"max_health":427,"fishing_luck":2.5,"title":"navigator","gifted":true},"quests":["dock"]}`
	path := writeServeConfig(t, `{"format_version":1,"gameplay":{"enabled_modes":["farm","arena"],
		"character_templates":[{"key":"pilot","name":"Pilot","initial":`+initial+`}],"arena_victory":{"gold":41}}}`)
	c, err := loadServeSettings([]string{"-config", path})
	if err != nil {
		t.Fatal(err)
	}
	layouts, err := exploration.Load("")
	if err != nil {
		t.Fatal(err)
	}
	modes, err := c.modeConfigs(layouts)
	if err != nil || len(modes) != 2 || modes["farm"].MaxPlayers < 1 || modes["arena"].MaxPlayers < 1 {
		t.Fatalf("wrong enabled modes %v: %v", modes, err)
	}
	templates, err := c.Gameplay.templates()
	if err != nil || len(templates) != 1 || templates[0].Key != "pilot" || string(templates[0].Initial) != initial {
		t.Fatalf("template or its extra designer fields changed: %v", err)
	}
	admit, _ := backend.PositionProgress("arena")
	data, err := admit(backend.Character{Save: backend.CharacterSave{FormatVersion: 1, Data: templates[0].Initial}})
	var profile combat.PlayerProfile
	if err != nil || json.Unmarshal(data, &profile) != nil || profile.Attributes.MaxHealth == nil || *profile.Attributes.MaxHealth != 427 {
		t.Fatal("configured combat attribute did not reach the native profile", err)
	}
	if reward := c.Gameplay.victory(); reward.Gold != 41 || reward.Item.Quantity != 0 || reward.Validate() != nil {
		t.Fatal("gold-only victory retained the default item")
	}
}

func TestGameplayInvalidRules(t *testing.T) {
	layouts, err := exploration.Load("")
	if err != nil {
		t.Fatal(err)
	}
	for name, rules := range map[string]string{
		"typo":           `"arena_loot":{}`,
		"empty modes":    `"enabled_modes":[]`,
		"unknown mode":   `"enabled_modes":["raids"]`,
		"duplicate mode": `"enabled_modes":["farm","farm"]`,
		"missing child":  `"enabled_modes":["expedition"]`,
		"missing parent": `"enabled_modes":["forest-chamber"]`,
		"no templates":   `"character_templates":[]`,
		"duplicate templates": `"character_templates":[{"key":"a","name":"A","initial":{"level":1}},
				{"key":"a","name":"B","initial":{"level":2}}]`,
		"save not object": `"character_templates":[{"key":"a","name":"A","initial":[] }]`,
		"level range":     `"character_templates":[{"key":"a","name":"A","initial":{"level":0}}]`,
		"attribute range": `"character_templates":[{"key":"a","name":"A","initial":{"level":1,"attributes":{"move_units_per_tick":2001}}}]`,
		"reward type":     `"arena_victory":{"gold":"100"}`,
		"empty reward":    `"arena_victory":{}`,
		"negative gold":   `"arena_victory":{"gold":-1}`,
		"missing item":    `"arena_victory":{"item":{"quantity":12}}`,
		"reward range":    `"arena_victory":{"item":{"key":"prize","quantity":1000001}}`,
	} {
		t.Run(name, func(t *testing.T) {
			file := writeServeConfig(t, `{"format_version":1,"gameplay":{`+rules+`}}`)
			settings, err := loadServeSettings([]string{"-config", file})
			if err == nil {
				_, err = settings.modeConfigs(layouts)
			}
			if err == nil {
				t.Fatal("accepted invalid gameplay configuration")
			}
		})
	}
}

func TestShippedGameplayRulesMatchDefaults(t *testing.T) {
	c, err := loadServeSettings([]string{"-config", "../../configs/config.example.json"})
	if err != nil {
		t.Fatal(err)
	}
	templates, err := c.Gameplay.templates()
	if err != nil {
		t.Fatal(err)
	}
	defaults := defaultServeSettings().Gameplay
	base, err := defaults.templates()
	if err != nil || len(templates) != 1 || templates[0].Name != base[0].Name || templates[0].Key != base[0].Key ||
		c.Gameplay.victory() != defaults.victory() {
		t.Fatal("shipped gameplay differs from built-in defaults", err)
	}
	var configured, embedded map[string]any
	if json.Unmarshal(templates[0].Initial, &configured) != nil || json.Unmarshal(base[0].Initial, &embedded) != nil ||
		!reflect.DeepEqual(configured, embedded) {
		t.Fatal("example template differs from embedded default")
	}
}
