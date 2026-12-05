//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package catalog

import (
	"fmt"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

func activityRules(settings Settings) (map[string]game.ActivityRule, bool) {
	if settings.Activities != nil {
		return settings.Activities, false
	}
	return map[string]game.ActivityRule{
		"arena":  {Solo: true, Multiplayer: true, Players: 2},
		"skyway": {Solo: true, Multiplayer: true, Players: 2},
		"forest-trial": {Solo: true, Multiplayer: true, Players: 2, Dungeon: &dungeons.Rule{
			Entrances: []dungeons.Entrance{{Key: "camp", Map: "expedition", Radius: 1_000}},
			Reward: &dungeons.Reward{Delivery: dungeons.RewardStation,
				Point: &dungeons.RewardPoint{Position: spatial.Point{X: -3_300}, Radius: 1_500},
				Grant: dungeons.Assets{Item: assets.ItemStack{Key: "forest-cache", Quantity: 1}}},
		}},
	}, true
}

func (c *Catalog) configurePlayerEntry(settings Settings, activities map[string]game.ActivityRule, defaults bool) error {
	special := make(map[string]bool, len(settings.SpecialRoomModes))
	for _, key := range settings.SpecialRoomModes {
		if _, enabled := c.configs[key]; !enabled || special[key] {
			return fmt.Errorf("gameplay.special_room_modes requires distinct enabled modes, got %q", key)
		}
		special[key] = true
	}
	questModes := make(map[string]bool)
	for _, quest := range c.start.Definition().Quests {
		if quest.RoomVariant != "" {
			questModes[quest.RoomVariant] = true
		}
	}
	for i := range c.modes {
		mode := &c.modes[i]
		rule, offered := activities[mode.Key]
		if special[mode.Key] {
			if mode.Parent != "" || mode.IndependentVisitPolicy || questModes[mode.Key] || offered && !defaults {
				return fmt.Errorf("mode %q cannot combine special room entry with linked, quest or activity entry", mode.Key)
			}
			continue
		}
		mode.PlayerEntry = backend.WorldPlayerRoom
		if !offered {
			continue
		}
		capacity := mode.Options.Config.MaxPlayers
		if defaults && capacity == 1 {
			rule.Multiplayer, rule.Players = false, 0
		}
		if rule.Multiplayer && rule.Players == 0 {
			rule.Players = capacity
		}
		if mode.Parent != "" || mode.PersonalWorld || mode.Persistent || questModes[mode.Key] ||
			!rule.Solo && !rule.Multiplayer || !rule.Multiplayer && rule.Players != 0 ||
			rule.Multiplayer && (rule.Players < 2 || rule.Players > capacity) {
			return fmt.Errorf("gameplay.activities.%s must be an independent temporary activity with a valid player count", mode.Key)
		}
		if mode.Key == "arena" && settings.ArenaRecovery {
			return fmt.Errorf("gameplay.arena_recovery requires arena to use special room entry")
		}
		worldPartyCapacity := 0
		if rule.Dungeon != nil {
			mode.FixedActivitySeats = true
			mode.Matchmaking.IndividualOnly = true
			mode.Matchmaking.ReversibleConfirmation = true
			mode.ActivityLoadTimeout = rule.Dungeon.LoadTimeout()
			if rule.Dungeon.Schedule != nil {
				mode.ActivityOpen = rule.Dungeon.Schedule.Allows
			}
			if rule.Multiplayer && mode.Matchmaking.ConfirmationTimeout == 0 {
				mode.Matchmaking.ConfirmationTimeout = 30 * time.Second
			}
			for _, entrance := range rule.Dungeon.Entrances {
				if _, enabled := c.configs[entrance.Map]; !enabled {
					return fmt.Errorf("gameplay.activities.%s uses disabled entrance map %q", mode.Key, entrance.Map)
				}
			}
			if rule.Multiplayer && len(rule.Dungeon.Entrances) == 0 {
				return fmt.Errorf("gameplay.activities.%s requires a world entrance for multiplayer", mode.Key)
			}
			if rule.Multiplayer {
				worldPartyCapacity = capacity
			}
		}
		mode.PlayerEntry, mode.ActivityPlayers = backend.ActivityPlayerRoom, rule.Players
		mode.Options.EndWhenVacant = true
		mode.Options.Recovery = nil
		if rule.Multiplayer && len(mode.Matchmaking.WaitStages) == 0 {
			mode.Matchmaking.WaitStages = []backend.MatchWaitStage{{}}
		}
		c.activities = append(c.activities, game.Activity{Key: mode.Key, Name: mode.Name, WorldPartyCapacity: worldPartyCapacity, ActivityRule: rule.CloneDefinition()})
	}
	if !defaults {
		for key := range activities {
			if _, enabled := c.configs[key]; !enabled {
				return fmt.Errorf("gameplay.activities contains disabled or unknown mode %q", key)
			}
		}
	}
	return nil
}
