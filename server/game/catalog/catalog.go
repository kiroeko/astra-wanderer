//go:build amd64 && (windows || (linux && cgo))

package catalog

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/native"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
)

// Catalog is the validated content shared by check-config and the live host.
type Catalog struct {
	Configs      map[string]netcode.RoomConfig
	Templates    game.TemplateCatalog
	Growth       game.GrowthRules
	Layouts      map[string]*exploration.Layout
	modes        []backend.Mode
	declarations map[string]modeDeclaration
}

func Load(settings Settings, mapPath string, defaults RoomSettings, overrides map[string]json.RawMessage,
	properties map[string][]string, stringProperties map[string]map[string][]string, confirmationSeconds map[string]int,
	waitStages map[string][]backend.MatchWaitStage) (*Catalog, error) {
	templates, growth, err := settings.templates()
	if err != nil {
		return nil, err
	}
	layouts, err := exploration.Load(mapPath)
	if err != nil {
		return nil, fmt.Errorf("load exploration maps: %w", err)
	}
	declarations, err := declareModes(layouts)
	if err != nil {
		return nil, err
	}
	configs, err := settings.roomConfigs(declarations, defaults, overrides, properties, stringProperties, confirmationSeconds, waitStages)
	if err != nil {
		return nil, err
	}
	c := &Catalog{Configs: configs, Templates: templates, Growth: growth,
		Layouts: make(map[string]*exploration.Layout), declarations: make(map[string]modeDeclaration)}
	availableRecovery := make(map[string]bool)
	for _, declaration := range declarations {
		rule := declaration.rules
		if rule.payout != nil {
			payout, err := rule.payout(settings)
			if err != nil {
				return nil, err
			}
			declaration.payout = &payout
		}
		cfg, enabled := configs[declaration.key]
		if !enabled {
			continue
		}
		mode, err := rule.describe(c, settings, declaration, cfg)
		if err != nil {
			return nil, err
		}
		mode.Key = declaration.key
		if mode.Labels == nil {
			mode.Labels = []string{"language", "purpose"}
		}
		mode.Options.Config = cfg
		mode.Options.Ruleset = rule.id
		if rule.requestRecovery != nil && rule.requestRecovery(settings) && mode.Parent == "" {
			mode.Options.Recovery = &netcode.RoomRecovery{}
			availableRecovery[rule.id] = true
		}
		if err := mode.Options.ValidateContract(); err != nil {
			return nil, fmt.Errorf("mode %s: %w", mode.Key, err)
		}
		if len(declaration.personalSignals) != 0 {
			personal := mode.Options
			personal.SignalNames = declaration.personalSignals
			if err := personal.ValidateContract(); err != nil {
				return nil, fmt.Errorf("personal mode %s: %w", mode.Key, err)
			}
		}
		c.declarations[mode.Key] = declaration
		if declaration.layout != nil {
			c.Layouts[mode.Key] = declaration.layout
		}
		c.modes = append(c.modes, mode)
	}
	for _, rule := range rulesets {
		if rule.requestRecovery != nil && rule.requestRecovery(settings) && !availableRecovery[rule.id] {
			return nil, fmt.Errorf("gameplay.%s requires an enabled top-level mode using %s", rule.recoverySetting, rule.id)
		}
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
		mode.PreferFilledRooms = preferFilled[mode.Key]
		mode.MatchLevel = game.CharacterLevel
		mode.StringProperties = stringProperties[mode.Key]
		mode.Matchmaking.ConfirmationTimeout = time.Duration(confirmationSeconds[mode.Key]) * time.Second
		mode.Matchmaking.WaitStages = waitStages[mode.Key]
		if props, ok := properties[mode.Key]; ok {
			mode.NumericProperties = props
		} else {
			mode.NumericProperties = slices.Clone(c.declarations[mode.Key].rules.defaultProperties)
		}
	}
	return c, nil
}

// Definitions adapts the same mode catalog for a matcher with no local simulation.
func (c *Catalog) Definitions() []backend.Mode { return slices.Clone(c.modes) }

func (c *Catalog) ArenaVictory() *backend.Payout {
	if payout := c.declarations["arena"].payout; payout != nil {
		copy := *payout
		return &copy
	}
	return nil
}

// Modes binds the validated definitions to the simulation and durable effects.
func (c *Catalog) Modes(lib *native.Library, rewards *backend.RewardQueue, effects *outbox.Journal) []backend.Mode {
	modes := c.Definitions()
	for i := range modes {
		mode := &modes[i]
		declaration := c.declarations[mode.Key]
		mode.Options.NewWorld = func(initial []byte) (netcode.World, error) {
			return declaration.rules.newWorld(lib, declaration.layout, initial)
		}
		if bind := declaration.rules.bind; bind != nil {
			bind(mode, declaration, rewards, effects)
		}
	}
	return modes
}
