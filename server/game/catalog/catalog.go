//go:build amd64 && (windows || (linux && cgo))

package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/farm"
	"github.com/kiroeko/astra-wanderer/server/game/native"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
)

// Catalog is the validated content shared by check-config and the live host.
type Catalog struct {
	Configs           map[string]netcode.RoomConfig
	Templates         []backend.CharacterTemplate
	ArenaVictory      *backend.Payout
	Growth            game.GrowthRules
	Layouts           map[string]*exploration.Layout
	modes             []backend.Mode
	ProjectileActions map[string][]uint32
}

func Load(settings Settings, mapPath string, defaults RoomSettings, overrides map[string]json.RawMessage,
	properties map[string][]string, stringProperties map[string]map[string][]string, confirmationSeconds map[string]int,
	waitStages map[string][]backend.MatchWaitStage) (*Catalog, error) {
	templates, projectileActions, growth, err := settings.templates()
	if err != nil {
		return nil, err
	}
	payout := settings.victory()
	if err := payout.Validate(); err != nil {
		return nil, errors.New("gameplay.arena_victory requires a valid gold or item award")
	}
	layouts, err := exploration.Load(mapPath)
	if err != nil {
		return nil, fmt.Errorf("load exploration maps: %w", err)
	}
	configs, err := settings.roomConfigs(layouts, defaults, overrides, properties, stringProperties, confirmationSeconds, waitStages)
	if err != nil {
		return nil, err
	}
	c := &Catalog{Configs: configs, Templates: templates, Layouts: make(map[string]*exploration.Layout), ProjectileActions: projectileActions, Growth: growth}
	if _, enabled := configs["arena"]; settings.ArenaRecovery && !enabled {
		return nil, errors.New("gameplay.arena_recovery requires the arena mode")
	}
	if _, enabled := configs["arena"]; enabled {
		c.ArenaVictory = &payout
		initial, err := native.ArenaInitial(settings.CombatAttributeView)
		if err != nil {
			return nil, fmt.Errorf("gameplay.combat_attribute_view: %w", err)
		}
		admit, checkpoint := game.PositionProgress("arena", nil, growth)
		c.modes = append(c.modes, backend.Mode{Key: "arena", Ranked: true, Labels: []string{"language", "purpose"},
			AdmissionData: admit, Checkpoint: checkpoint, Options: netcode.RoomOptions{Ruleset: native.ArenaRuleset, Actions: native.ArenaActions(),
				Initial: initial, StateGraphs: []*netcode.StateGraph{native.CombatAttributesSchema},
				VisibleActor: func(receiver, other netcode.ActorState) bool { return receiver.Space == other.Space }}})
		if settings.ArenaRecovery {
			c.modes[len(c.modes)-1].Options.Recovery = &netcode.RoomRecovery{}
		}
	}
	if _, enabled := configs[farm.Mode]; enabled {
		c.modes = append(c.modes, game.FarmMode())
	}
	expeditionRecoveryEnabled := false
	for i := range layouts {
		layout := &layouts[i]
		cfg, enabled := configs[layout.Key]
		if !enabled {
			continue
		}
		layout.Capacity = cfg.MaxPlayers
		initial, err := layout.RoomInitial()
		if err != nil {
			return nil, err
		}
		view, err := layout.View()
		if err != nil {
			return nil, err
		}
		public, err := json.Marshal(view)
		if err != nil {
			return nil, err
		}
		c.Layouts[layout.Key] = layout
		admit, checkpoint := game.PositionProgress(layout.Key, projectileActions, growth)
		c.modes = append(c.modes, backend.Mode{Key: layout.Key, Name: layout.Name, Parent: layout.Parent,
			PublicMap: public, Labels: []string{"language", "purpose"}, AdmissionData: admit, Checkpoint: checkpoint,
			PersonalWorld: true, PersonalAdmission: game.PersonalPositionAdmission(projectileActions, growth),
			Options: netcode.RoomOptions{Initial: initial, Ruleset: native.ExpeditionRuleset, Actions: native.ExpeditionActions(layout.ProjectileSkills()),
				StateGraphs: []*netcode.StateGraph{exploration.WorldObjectsGraphSchema}}})
		if settings.ExpeditionRecovery && layout.Parent == "" {
			c.modes[len(c.modes)-1].Options.Recovery = &netcode.RoomRecovery{}
			expeditionRecoveryEnabled = true
		}
	}
	if settings.ExpeditionRecovery && !expeditionRecoveryEnabled {
		return nil, errors.New("gameplay.expedition_recovery requires an enabled top-level expedition map")
	}
	preferFilled := make(map[string]bool, len(settings.PreferFilledRooms))
	for _, key := range settings.PreferFilledRooms {
		_, enabled := configs[key]
		layout := c.Layouts[key]
		if !enabled || preferFilled[key] || layout != nil && layout.Parent != "" {
			return nil, fmt.Errorf("gameplay.prefer_filled_rooms requires distinct enabled top-level modes, got %q", key)
		}
		preferFilled[key] = true
	}
	for i := range c.modes {
		mode := &c.modes[i]
		mode.Options.Config = configs[mode.Key]
		mode.PreferFilledRooms = preferFilled[mode.Key]
		mode.MatchLevel = game.CharacterLevel
		mode.StringProperties = stringProperties[mode.Key]
		mode.Matchmaking.ConfirmationTimeout = time.Duration(confirmationSeconds[mode.Key]) * time.Second
		mode.Matchmaking.WaitStages = waitStages[mode.Key]
		if props, ok := properties[mode.Key]; ok {
			mode.NumericProperties = props
		} else if mode.Key == "arena" || c.Layouts[mode.Key] != nil {
			mode.NumericProperties = []string{"pace", "rating"}
		}
	}
	return c, nil
}

// Definitions adapts the same mode catalog for a matcher with no local simulation.
func (c *Catalog) Definitions() []backend.Mode { return slices.Clone(c.modes) }

// Modes binds the validated definitions to the simulation and durable effects.
func (c *Catalog) Modes(lib *native.Library, rewards *backend.RewardQueue, effects *outbox.Journal) []backend.Mode {
	modes := c.Definitions()
	for i := range modes {
		mode := &modes[i]
		if mode.Key == "arena" {
			mode.Options.NewWorld = lib.NewArena
			payout := c.ArenaVictory
			mode.Options.CommitEvents = game.OnDefeat(rewards, mode.Key, native.ArenaDefeatedEvent, native.ArenaNPC, payout.Gold, payout.Item)
		} else if layout := c.Layouts[mode.Key]; layout != nil {
			mode.Options.NewWorld = func([]byte) (netcode.World, error) { return lib.NewExpeditionLayout(layout) }
			mode.PendingRoomResults = func(room string) (bool, []netcode.Tick) { return game.PendingPersonalExpeditionResults(effects, room) }
			mode.PreparePersonalRoom = func(_ context.Context, personal backend.PersonalRoom, options netcode.RoomOptions) (netcode.RoomOptions, error) {
				options.CommitEvents = game.PersonalExpeditionResults(personal, effects.Submit, native.ArenaDefeatedEvent, native.ArenaNPC, layout)
				if len(layout.CriticalEncounters) > 0 {
					options.SignalNames = []string{exploration.EncounterResetSignal}
				}
				if options.Recovery != nil {
					options.Recovery.RetrySignals = len(options.SignalNames) != 0
					options.Recovery.ReadyToCapture = func() bool { return !effects.PendingScope(personal.RoomID) }
				}
				return options, nil
			}
			if layout.Drop != nil {
				mode.Options.CommitEvents = game.GuardDropCommitter(effects.Submit, native.ArenaDefeatedEvent, *layout.Drop, layout.Key)
			}
		}
	}
	return modes
}
