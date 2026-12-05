//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

func TestGameplayRuleSelectionAndFullCharacterSave(t *testing.T) {
	const initial = `{"level":1,"attributes":{"max_health":427,"fishing_luck":2.5,"title":"navigator","gifted":true},"quests":["dock"]}`
	path := writeServeConfig(t, `{"format_version":1,"gameplay":{"enabled_modes":["farm","arena"],
		"prefer_filled_rooms":["arena"],
		"starting_character":"pilot",
		"character_templates":[{"key":"pilot","name":"Pilot","initial":`+initial+`}],"arena_victory":{"gold":41}}}`)
	c, err := loadServeSettings([]string{"-config", path})
	if err != nil {
		t.Fatal(err)
	}
	modes := c.catalog.RoomConfigs()
	if len(modes) != 2 || modes["farm"].MaxPlayers < 1 || modes["arena"].MaxPlayers < 1 {
		t.Fatalf("wrong enabled modes: %v", modes)
	}
	for _, mode := range c.catalog.Definitions() {
		if mode.PreferFilledRooms != (mode.Key == "arena") {
			t.Fatalf("public discovery preference did not reach mode %q", mode.Key)
		}
	}
	templates := c.catalog.Templates().Public()
	if len(templates) != 1 || templates[0].Key != "pilot" || string(templates[0].Initial) != initial {
		t.Fatalf("template or its extra designer fields changed: %+v", templates)
	}
	admit, _ := game.PositionProgress("arena", c.catalog.Templates(), game.DefaultGrowthRules())
	saved := strings.Replace(initial, `"level":1`, `"level":3`, 1)
	data, err := admit(characters.Profile{Template: "pilot", Save: characters.Save{FormatVersion: 1, Data: []byte(saved)}})
	var profile combat.PlayerProfile
	if err != nil || json.Unmarshal(data, &profile) != nil || profile.Attributes.MaxHealth == nil || *profile.Attributes.MaxHealth != 437 {
		t.Fatal("configured base health plus two levels of growth did not reach the native profile", err)
	}
	if reward := c.catalog.ArenaVictory(); reward == nil || reward.Gold != 41 || reward.Item.Quantity != 0 || reward.Validate() != nil {
		t.Fatal("gold-only victory retained the default item")
	}
}

func TestGameplayInvalidRules(t *testing.T) {
	for name, rules := range map[string]string{
		"typo":                      `"arena_loot":{}`,
		"empty modes":               `"enabled_modes":[]`,
		"unknown mode":              `"enabled_modes":["raids"]`,
		"duplicate mode":            `"enabled_modes":["farm","farm"]`,
		"missing child":             `"enabled_modes":["expedition"]`,
		"missing parent":            `"enabled_modes":["forest-chamber"]`,
		"unknown quick-join mode":   `"prefer_filled_rooms":["raids"]`,
		"disabled quick-join mode":  `"enabled_modes":["arena"],"prefer_filled_rooms":["farm"]`,
		"duplicate quick-join mode": `"prefer_filled_rooms":["farm","farm"]`,
		"child quick-join mode":     `"prefer_filled_rooms":["forest-chamber"]`,
		"no templates":              `"character_templates":[]`,
		"duplicate templates": `"character_templates":[{"key":"a","name":"A","initial":{"level":1}},
				{"key":"a","name":"B","initial":{"level":2}}]`,
		"reserved projectile action": `"character_templates":[{"key":"a","name":"A","initial":{},"projectile_actions":[4]}]`,
		"duplicate projectile grant": `"character_templates":[{"key":"a","name":"A","initial":{},"projectile_actions":[9,10,9]}]`,
		"skill effect missing from map": `"character_templates":[{"key":"vanguard","name":"A","initial":{},"skill_growth":[
			{"key":"normal-attack","name":"Normal","action":1},{"key":"skill","name":"Skill","action":250},
			{"key":"ultimate","name":"Ultimate","action":10}]}]`,
		"experience item is not a material": `"inventory":{"items":{"character-exp-small":{"category":"food"}}}`,
		"save not object":                   `"character_templates":[{"key":"a","name":"A","initial":[] }]`,
		"level range":                       `"character_templates":[{"key":"a","name":"A","initial":{"level":0}}]`,
		"new character level":               `"character_templates":[{"key":"a","name":"A","initial":{"level":2}}]`,
		"attribute range":                   `"character_templates":[{"key":"a","name":"A","initial":{"level":1,"attributes":{"move_units_per_tick":2001}}}]`,
		"invalid saved growth":              `"character_templates":[{"key":"a","name":"A","initial":{"growth":"starter"}}]`,
		"reward type":                       `"arena_victory":{"gold":"100"}`,
		"empty reward":                      `"arena_victory":{}`,
		"negative gold":                     `"arena_victory":{"gold":-1}`,
		"missing item":                      `"arena_victory":{"item":{"quantity":12}}`,
		"reward range":                      `"arena_victory":{"item":{"key":"prize","quantity":1000001}}`,
		"shop grants unique important item": `"inventory":{"items":{"keepsake":{"category":"important"}}},
		     "shop":[{"key":"unique","name":"Keepsake","currency":"gold","price":"1","reward":{"items":[{"key":"keepsake","quantity":1}]}}]`,
	} {
		t.Run(name, func(t *testing.T) {
			file := writeServeConfig(t, `{"format_version":1,"gameplay":{`+rules+`}}`)
			_, err := loadServeSettings([]string{"-config", file})
			if err == nil {
				t.Fatal("accepted invalid gameplay configuration")
			}
		})
	}
}

func TestGameplayCanBindThreeRangedSkills(t *testing.T) {
	file := writeServeConfig(t, `{"format_version":1,"gameplay":{"character_templates":[
		{"key":"vanguard","name":"Archer","initial":{},"skill_growth":[
			{"key":"normal-attack","name":"Normal","action":8,"damage_per_level":1},
			{"key":"skill","name":"Skill","action":9,"damage_per_level":2},
			{"key":"ultimate","name":"Ultimate","action":10,"damage_per_level":3}]}]}}`)
	settings, err := loadServeSettings([]string{"-config", file})
	if err != nil {
		t.Fatal(err)
	}
	archer := settings.catalog.Templates().Definitions()[0]
	if archer.SkillGrowth[0].Action != 8 || !slices.Equal(archer.ProjectileActions, []uint32{8, 9, 10}) {
		t.Fatalf("three ranged skills were not configured for use: %+v", archer)
	}
}

func TestShippedGameplayRulesMatchDefaults(t *testing.T) {
	c, err := loadServeSettings([]string{"-config", "../../configs/config.example.json"})
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	defaults, err := loadServeSettings(nil)
	if err != nil {
		t.Fatal(err)
	}
	templates, base := c.catalog.Templates().Definitions(), defaults.catalog.Templates().Definitions()
	if len(templates) != len(base) || *c.catalog.ArenaVictory() != *defaults.catalog.ArenaVictory() {
		t.Fatal("shipped gameplay differs from built-in defaults", err)
	}
	for i, template := range templates {
		var configured, embedded map[string]any
		if template.Key != base[i].Key || template.Name != base[i].Name || !reflect.DeepEqual(template.UnlockCost, base[i].UnlockCost) ||
			!slices.Equal(template.ProjectileActions, base[i].ProjectileActions) ||
			json.Unmarshal(template.Initial, &configured) != nil || json.Unmarshal(base[i].Initial, &embedded) != nil ||
			!reflect.DeepEqual(configured, embedded) {
			t.Errorf("example template %q differs from embedded default", template.Key)
		}
	}
}
