//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package catalog

import (
	"fmt"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

func (c *Catalog) configurePlayerEntry(settings Settings) error {
	activities := settings.Activities
	defaults := activities == nil
	if defaults {
		activities = map[string]game.ActivityRule{
			"arena":  {Solo: true, Multiplayer: true, Players: 2},
			"skyway": {Solo: true, Multiplayer: true, Players: 2},
		}
	}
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
			if mode.Parent != "" || questModes[mode.Key] || offered && !defaults {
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
		mode.PlayerEntry, mode.ActivityPlayers = backend.ActivityPlayerRoom, rule.Players
		mode.Options.EndWhenVacant = true
		mode.Options.Recovery = nil
		if rule.Multiplayer && len(mode.Matchmaking.WaitStages) == 0 {
			mode.Matchmaking.WaitStages = []backend.MatchWaitStage{{}}
		}
		c.activities = append(c.activities, game.Activity{Key: mode.Key, Name: mode.Name, ActivityRule: rule})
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
