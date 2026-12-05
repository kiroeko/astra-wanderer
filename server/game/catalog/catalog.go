//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package catalog

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/native"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
)

// Catalog is the validated content shared by check-config and the live host.
type Catalog struct {
	configs      map[string]netcode.RoomConfig
	templates    roles.TemplateCatalog
	growth       game.GrowthRules
	start        game.PlayerStart
	layouts      map[string]*exploration.Layout
	modes        []backend.Mode
	activities   []game.Activity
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
	if err := templates.ValidateMapSkills(layouts); err != nil {
		return nil, err
	}
	declarations, err := declareModes(layouts)
	if err != nil {
		return nil, err
	}
	startMode, template := settings.StartingWorld, settings.StartingCharacter
	if startMode == "" {
		startMode = "expedition"
	}
	if template == "" {
		template = "vanguard"
	}
	var start game.PlayerStart
	foundStart := false
	for i, layout := range layouts {
		if layout.Key == startMode {
			layout, err = layout.WithStartingBeacon()
			if err != nil {
				return nil, fmt.Errorf("starting world %q: %w", startMode, err)
			}
			layouts[i] = layout
			start, err = game.NewPlayerStart(templates, template, layout)
			if err != nil {
				return nil, err
			}
			foundStart = true
			break
		}
	}
	if !foundStart {
		return nil, fmt.Errorf("gameplay.starting_world %q is missing from the map catalog", startMode)
	}
	questLayouts := make(map[string]*exploration.Layout, len(layouts))
	for i := range layouts {
		questLayouts[layouts[i].Key] = &layouts[i]
	}
	start, err = start.WithInventory(settings.Inventory, growth)
	if err != nil {
		return nil, fmt.Errorf("gameplay.inventory: %w", err)
	}
	start, err = start.WithFood(settings.Food)
	if err != nil {
		return nil, fmt.Errorf("gameplay.food: %w", err)
	}
	start, err = start.WithQuests(settings.Quests, questLayouts)
	if err != nil {
		return nil, fmt.Errorf("gameplay.quests: %w", err)
	}
	start, err = start.WithObjectives(settings.Objectives, questLayouts)
	if err != nil {
		return nil, fmt.Errorf("gameplay.objectives: %w", err)
	}
	start, err = start.WithProgression(settings.PlayerProgression)
	if err != nil {
		return nil, fmt.Errorf("gameplay.player_progression: %w", err)
	}
	start, err = start.WithStamina(settings.Stamina)
	if err != nil {
		return nil, fmt.Errorf("gameplay.stamina: %w", err)
	}
	start, err = start.WithProfiles(settings.Profiles)
	if err != nil {
		return nil, fmt.Errorf("gameplay.profiles: %w", err)
	}
	if err := start.ValidateAcquisitionInventory(templates, growth.DuplicateOverflow); err != nil {
		return nil, fmt.Errorf("gameplay.character_templates: %w", err)
	}
	start, err = start.WithAffinityUnlocks(templates)
	if err != nil {
		return nil, fmt.Errorf("gameplay.character_templates: %w", err)
	}
	start, err = start.WithShop(settings.Shop)
	if err != nil {
		return nil, fmt.Errorf("gameplay.shop: %w", err)
	}
	knownModes := make(map[string]bool, len(declarations))
	for _, declaration := range declarations {
		knownModes[declaration.key] = true
	}
	activities, defaultActivities := activityRules(settings)
	if defaultActivities {
		delete(activities, startMode)
	}
	questDungeons := make(map[string]*dungeons.Rule)
	questMaps := make(map[string]bool)
	for _, quest := range start.Definition().Quests {
		if quest.RoomVariant != "" {
			questMaps[quest.RoomVariant] = true
		}
		if quest.RoomVariant != "" && defaultActivities {
			delete(activities, quest.RoomVariant)
		}
		if quest.Dungeon != nil {
			questDungeons[quest.RoomVariant] = quest.Dungeon
		}
	}
	worldPolicies := maps.Clone(settings.Worlds)
	if worldPolicies == nil {
		worldPolicies = make(map[string]game.WorldPolicy)
	}
	for key, rule := range activities {
		if rule.Dungeon == nil || questLayouts[key] == nil {
			continue
		}
		if existing, configured := worldPolicies[key]; configured && !existing.EndsWhenVacant() {
			return nil, fmt.Errorf("dungeon %q requires a temporary world without saved map changes", key)
		}
		worldPolicies[key] = game.WorldPolicy{Lifetime: game.WorldTemporary}
	}
	start, err = start.WithWorldPolicies(worldPolicies, questLayouts, knownModes)
	if err != nil {
		return nil, fmt.Errorf("gameplay.worlds: %w", err)
	}
	scaling := exploration.DefaultEncounterScaling()
	if settings.WorldCombat != nil {
		scaling = *settings.WorldCombat
	}
	if err := scaling.Validate(); err != nil {
		return nil, fmt.Errorf("gameplay.world_combat: %w", err)
	}
	inventoryRules := start.Definition().Inventory
	characterEffects := start.Definition().Food.Effects
	for i := range declarations {
		declaration := &declarations[i]
		if layout := declaration.layout; layout != nil && layout.Parent == "" && !layout.Home {
			if policy, _ := start.WorldPolicy(layout.Key); policy.Lifetime == game.WorldPermanent {
				compiled, err := layout.WithStartingBeacon()
				if err != nil {
					return nil, fmt.Errorf("starting world %q: %w", layout.Key, err)
				}
				declaration.layout = &compiled
				questLayouts[layout.Key] = &compiled
			}
		}
		if layout := declaration.layout; layout != nil && layout.Spatial != nil {
			policy, _ := start.WorldPolicy(layout.RootMap())
			compiled := *layout
			compiled.SpatialCampaign = policy.UsesSavedWorld() || questMaps[layout.Key]
			declaration.layout = &compiled
			questLayouts[declaration.key] = &compiled
		}
		if activity := activities[declaration.key]; activity.Dungeon != nil {
			rule := activity.CloneDefinition().Dungeon
			compiled, err := start.CompileDungeon(*rule, declaration.layout, questLayouts, templates)
			if err != nil {
				return nil, fmt.Errorf("gameplay.activities.%s.dungeon: %w", declaration.key, err)
			}
			declaration.layout, declaration.dungeon = compiled, rule
			questLayouts[declaration.key] = compiled
		}
		if rule := questDungeons[declaration.key]; rule != nil {
			compiled, err := rule.CompileQuestDungeon(declaration.layout)
			if err != nil {
				return nil, fmt.Errorf("quest dungeon %s: %w", declaration.key, err)
			}
			declaration.layout = compiled
			questLayouts[declaration.key] = compiled
		}
		if layout := declaration.layout; layout != nil && !layout.Home {
			compiled := *layout
			skills := compiled.ProjectileSkills()
			compiled.ProjectileFlightLimit = templates.ProjectileFlightLimit(skills)
			if declaration.dungeon != nil {
				trialLimit, err := declaration.dungeon.Lineup.ProjectileFlightLimit(skills)
				if err != nil {
					return nil, fmt.Errorf("map %q trial combat: %w", compiled.Key, err)
				}
				compiled.ProjectileFlightLimit = max(compiled.ProjectileFlightLimit, trialLimit)
			}
			declaration.layout = &compiled
			questLayouts[declaration.key] = &compiled
		}
		if layout := declaration.layout; layout != nil {
			if err := layout.ResolveSkillEffects(characterEffects); err != nil {
				return nil, err
			}
		}
	}
	configs, err := settings.roomConfigs(declarations, defaults, overrides, properties, stringProperties, confirmationSeconds, waitStages)
	if err != nil {
		return nil, err
	}
	for key := range questDungeons {
		if _, enabled := configs[key]; !enabled {
			return nil, fmt.Errorf("quest dungeon %q requires an enabled room mode", key)
		}
	}
	c := &Catalog{configs: configs, templates: templates, growth: growth, start: start,
		layouts: questLayouts, declarations: make(map[string]modeDeclaration)}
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
		if layout := declaration.layout; layout != nil {
			policy, defined := start.WorldPolicy(layout.RootMap())
			if layout.Home && (!defined || !policy.RecordChanges || policy.Lifetime != game.WorldPermanent) {
				return nil, fmt.Errorf("home map %q requires a permanent saved world", layout.Key)
			}
			declaration.recordChanges = !defined || policy.RecordChanges
			declaration.temporary = defined && policy.Lifetime == game.WorldTemporary
			if layout.HasGroundLoot() && (layout.Home || policy.Lifetime != game.WorldPermanent) {
				return nil, fmt.Errorf("map %q must belong to a permanent adventure world to configure ground loot", layout.Key)
			}
			if len(layout.BossRewards) != 0 && (!defined || policy.Lifetime != game.WorldPermanent || !policy.RecordChanges) {
				return nil, fmt.Errorf("map %q requires a permanent saved world for boss reward stations", layout.Key)
			}
			if defined && policy.Lifetime == game.WorldPermanent && layout.DungeonGuardCount() != 0 {
				compiled := *layout
				if compiled.EncounterScaling == nil {
					compiled.EncounterScaling = &scaling
				}
				declaration.layout = &compiled
				questLayouts[layout.Key] = &compiled
			} else if layout.EncounterScaling != nil {
				return nil, fmt.Errorf("map %q cannot use world combat scaling outside a permanent exploration map with guards", layout.Key)
			}
			if err := validateMapInventory(declaration.layout, inventoryRules); err != nil {
				return nil, err
			}
			if layout.Spatial != nil && len(layout.WorldObjects) != 0 && (!defined || !policy.RecordChanges) {
				return nil, fmt.Errorf("spatial map %q requires a world that records mechanism changes", layout.Key)
			}
			if layout.Spatial != nil && len(layout.Portals) != 0 && (!defined || policy.Lifetime != game.WorldPermanent) {
				return nil, fmt.Errorf("linked spatial map %q requires a permanent world", layout.Key)
			}
			if declaration.layout.UsesWorldRank() {
				declaration.personalSignals = append(declaration.personalSignals, exploration.WorldRankSignal)
			}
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
		if policy, exists := start.WorldPolicy(mode.Key); exists {
			if mode.Persistent {
				return nil, fmt.Errorf("mode %q already owns a persistent activity", mode.Key)
			}
			mode.ProvisionedPersonalWorld = policy.UsesSavedWorld()
			mode.PersonalWorld = policy.UsesSavedWorld()
			mode.TemporaryPersonalWorld = mode.PersonalWorld && policy.Lifetime == game.WorldTemporary
			mode.Options.EndWhenVacant = policy.EndsWhenVacant()
		}
		mode.IndependentVisitPolicy = declaration.layout != nil && declaration.layout.Home
		mode.KeepWhileWorldOccupied = mode.PersonalWorld && !mode.TemporaryPersonalWorld &&
			declaration.layout != nil && len(declaration.layout.BossRewards) != 0
		mode.RequireOnlineOwnerForVisitors = mode.PersonalWorld && !declaration.temporary && !mode.IndependentVisitPolicy
		if rule.requestRecovery != nil && rule.requestRecovery(settings) && mode.Parent == "" && !mode.Options.EndWhenVacant {
			mode.Options.Recovery = &netcode.RoomRecovery{}
			availableRecovery[rule.recoverySetting] = true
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
		c.modes = append(c.modes, mode)
	}
	for _, rule := range rulesets {
		if rule.requestRecovery != nil && rule.requestRecovery(settings) && !availableRecovery[rule.recoverySetting] {
			return nil, fmt.Errorf("gameplay.%s requires an enabled top-level mode using %s", rule.recoverySetting, rule.id)
		}
	}
	preferFilled := make(map[string]bool, len(settings.PreferFilledRooms))
	for _, key := range settings.PreferFilledRooms {
		_, enabled := configs[key]
		layout := c.layouts[key]
		if !enabled || preferFilled[key] || layout != nil && layout.Parent != "" {
			return nil, fmt.Errorf("gameplay.prefer_filled_rooms requires distinct enabled top-level modes, got %q", key)
		}
		preferFilled[key] = true
	}
	for i := range c.modes {
		mode := &c.modes[i]
		mode.PreferFilledRooms = preferFilled[mode.Key]
		mode.MatchLevel = func(character backend.Character) int { return game.CharacterLevel(character.Profile) }
		mode.StringProperties = stringProperties[mode.Key]
		mode.Matchmaking.ConfirmationTimeout = time.Duration(confirmationSeconds[mode.Key]) * time.Second
		mode.Matchmaking.WaitStages = waitStages[mode.Key]
		if props, ok := properties[mode.Key]; ok {
			mode.NumericProperties = props
		} else {
			mode.NumericProperties = c.declarations[mode.Key].rules.defaultProperties
		}
		*mode = mode.CloneDefinition()
	}
	if err := c.configurePlayerEntry(settings, activities, defaultActivities); err != nil {
		return nil, err
	}
	return c, nil
}

// RoomConfigs returns independent rate and capacity values for diagnostics.
func (c *Catalog) RoomConfigs() map[string]netcode.RoomConfig { return maps.Clone(c.configs) }

func (c *Catalog) Templates() roles.TemplateCatalog { return c.templates }

func (c *Catalog) PlayerStart() game.PlayerStart { return c.start }

func (c *Catalog) NewService(store game.GameplayPersistence, configs game.GameplayConfigs) *game.Service {
	service := game.NewService(store, configs, c.layouts, c.growth, c.templates, c.start)
	service.SetActivities(c.activities)
	service.SetEnabledHomeModes(slices.Collect(maps.Keys(c.configs)))
	return service
}

// Definitions adapts the same mode catalog for a matcher with no local simulation.
func (c *Catalog) Definitions() []backend.Mode {
	modes := make([]backend.Mode, len(c.modes))
	for i, mode := range c.modes {
		modes[i] = mode.CloneDefinition()
	}
	return modes
}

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
