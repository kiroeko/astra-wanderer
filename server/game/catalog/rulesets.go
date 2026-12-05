//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/farm"
	"github.com/kiroeko/astra-wanderer/server/game/native"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

type modeCapacity struct {
	defaultPlayers, maxPlayers, npcReserve int
}

type modeDeclaration struct {
	key             string
	layout          *exploration.Layout
	rules           *rulesetDeclaration
	personalSignals []string
	payout          *backend.Payout
	dungeon         *dungeons.Rule
	recordChanges   bool
	temporary       bool
}

type rulesetDeclaration struct {
	id                string
	key               string // Empty for modes declared by the exploration map catalog.
	matchesLayout     func(*exploration.Layout) bool
	capacity          func(*exploration.Layout) modeCapacity
	eventBudget       func(int, int, *exploration.Layout) (int, error)
	describe          func(*Catalog, Settings, modeDeclaration, netcode.RoomConfig) (backend.Mode, error)
	native            bool
	newWorld          func(*native.Library, *exploration.Layout, []byte) (netcode.World, error)
	bind              func(*backend.Mode, modeDeclaration, *backend.RewardQueue, *outbox.Journal)
	recoverySetting   string
	requestRecovery   func(Settings) bool
	payout            func(Settings) (backend.Payout, error)
	personalSignals   func(*exploration.Layout) []string
	defaultProperties []string
}

var rulesets = []rulesetDeclaration{
	{
		id: native.ArenaRuleset, key: "arena", native: true,
		capacity: func(*exploration.Layout) modeCapacity {
			return modeCapacity{native.ArenaPlayerCapacity, native.ArenaPlayerCapacity, 1}
		},
		describe: describeArena,
		newWorld: func(lib *native.Library, _ *exploration.Layout, initial []byte) (netcode.World, error) {
			return lib.NewArena(initial)
		},
		bind: bindArenaEffects, payout: arenaPayout,
		recoverySetting: "arena_recovery", requestRecovery: func(s Settings) bool { return s.ArenaRecovery },
		defaultProperties: []string{"pace", "rating"},
	},
	{
		id: farm.ReplayRuleset, key: farm.Mode,
		capacity: func(*exploration.Layout) modeCapacity {
			return modeCapacity{netcode.MaxRoomPlayers, netcode.MaxRoomPlayers, 0}
		},
		describe: func(*Catalog, Settings, modeDeclaration, netcode.RoomConfig) (backend.Mode, error) {
			return backend.Mode{Name: "共耕农场", Persistent: true,
				Options: netcode.RoomOptions{Initial: []byte(`{"plots":{}}`), Actions: []netcode.ActionRegistration{},
					StateGraphs: []*netcode.StateGraph{farm.FarmGraphSchema()}, InspectState: farm.ProjectInspection}}, nil
		},
		newWorld: func(_ *native.Library, _ *exploration.Layout, initial []byte) (netcode.World, error) {
			return farm.NewWorld(initial)
		},
	},
	{
		id: native.ExpeditionRuleset, native: true,
		matchesLayout: func(layout *exploration.Layout) bool { return layout.Spatial == nil },
		capacity: func(layout *exploration.Layout) modeCapacity {
			return modeCapacity{layout.Capacity, netcode.MaxRoomPlayers, layout.MinimumGuardSlots()}
		},
		eventBudget: func(seats, actors int, layout *exploration.Layout) (int, error) {
			return native.ExpeditionEventBudget(native.ExpeditionFormationBodies(seats), actors, layout)
		}, describe: describeExpedition,
		newWorld: func(lib *native.Library, layout *exploration.Layout, initial []byte) (netcode.World, error) {
			if layout == nil {
				layout = new(exploration.Layout)
				if err := json.Unmarshal(initial, layout); err != nil {
					return nil, err
				}
			}
			return lib.NewFormationExpedition(layout)
		},
		bind: bindExpeditionEffects, recoverySetting: "expedition_recovery",
		requestRecovery: func(s Settings) bool { return s.ExpeditionRecovery }, defaultProperties: []string{"pace", "rating"},
		personalSignals: func(layout *exploration.Layout) []string {
			if len(layout.CriticalEncounters) != 0 {
				return []string{exploration.EncounterResetSignal}
			}
			return nil
		},
	},
	{
		id: native.SpatialExpeditionRuleset, native: true,
		matchesLayout: func(layout *exploration.Layout) bool { return layout.Spatial != nil },
		capacity: func(layout *exploration.Layout) modeCapacity {
			return modeCapacity{layout.Capacity, netcode.MaxRoomPlayers, layout.MinimumGuardSlots()}
		},
		eventBudget: func(seats, actors int, layout *exploration.Layout) (int, error) {
			return native.SpatialExpeditionEventBudget(seats, actors, layout), nil
		},
		describe: describeSpatialExpedition,
		newWorld: func(lib *native.Library, layout *exploration.Layout, initial []byte) (netcode.World, error) {
			return lib.NewSpatialExpedition(layout, initial)
		},
		bind: func(mode *backend.Mode, declaration modeDeclaration, _ *backend.RewardQueue, effects *outbox.Journal) {
			if declaration.layout.Dungeon != nil || declaration.layout.DungeonGuardCount() != 0 ||
				declaration.layout.PublishesSpatialGuardDefeats() || len(declaration.layout.RevivalPoints) != 0 {
				bindWorldRewards(mode, declaration, effects)
			}
		},
		recoverySetting: "expedition_recovery", requestRecovery: func(s Settings) bool { return s.ExpeditionRecovery },
	},
}

func declareModes(layouts []exploration.Layout) ([]modeDeclaration, error) {
	var modes []modeDeclaration
	seenRules := make(map[string]bool, len(rulesets))
	seenModes := make(map[string]bool)
	add := func(mode modeDeclaration) error {
		if seenModes[mode.key] {
			return fmt.Errorf("duplicate or reserved mode %q", mode.key)
		}
		seenModes[mode.key] = true
		modes = append(modes, mode)
		return nil
	}
	for i := range rulesets {
		rules := &rulesets[i]
		if rules.id == "" || seenRules[rules.id] || rules.describe == nil || rules.capacity == nil || rules.newWorld == nil {
			return nil, fmt.Errorf("invalid or duplicate ruleset declaration %q", rules.id)
		}
		seenRules[rules.id] = true
		if rules.key != "" {
			if err := add(modeDeclaration{key: rules.key, rules: rules}); err != nil {
				return nil, err
			}
			continue
		}
		for n := range layouts {
			layout := &layouts[n]
			if rules.matchesLayout != nil && !rules.matchesLayout(layout) {
				continue
			}
			var signals []string
			if rules.personalSignals != nil {
				signals = rules.personalSignals(layout)
			}
			if err := add(modeDeclaration{key: layout.Key, layout: layout, rules: rules, personalSignals: signals}); err != nil {
				return nil, err
			}
		}
	}
	return modes, nil
}

func describeArena(c *Catalog, settings Settings, declaration modeDeclaration, _ netcode.RoomConfig) (backend.Mode, error) {
	initial, err := native.ArenaInitial(settings.CombatAttributeView)
	if err != nil {
		return backend.Mode{}, fmt.Errorf("gameplay.combat_attribute_view: %w", err)
	}
	admit, checkpoint := roomProgress(declaration.key, roles.TemplateCatalog{}, c.growth)
	return backend.Mode{Ranked: true,
		AdmissionData: admit, Checkpoint: checkpoint, Options: netcode.RoomOptions{Actions: native.ArenaActions(),
			Initial: initial, StateGraphs: []*netcode.StateGraph{native.CombatAttributesSchema()},
			VisibleActor: func(receiver, other netcode.ActorState) bool { return receiver.Space == other.Space }}}, nil
}

func arenaPayout(settings Settings) (backend.Payout, error) {
	payout := settings.victory()
	if err := payout.Validate(); err != nil {
		return backend.Payout{}, fmt.Errorf("gameplay.arena_victory requires a valid gold or item award: %w", err)
	}
	return payout, nil
}

func bindArenaEffects(mode *backend.Mode, declaration modeDeclaration, rewards *backend.RewardQueue, _ *outbox.Journal) {
	payout := declaration.payout
	mode.Options.CommitEvents = game.OnDefeat(rewards.SubmitRoomResult, mode.Key, native.ArenaDefeatedEvent, native.ArenaNPC, payout.Gold, payout.Item)
}

func roomProgress(mapKey string, templates roles.TemplateCatalog, growth game.GrowthRules) (
	func(backend.Character) ([]byte, error), func(backend.Character, netcode.ActorState) (json.RawMessage, error),
) {
	admit, checkpoint := game.PositionProgress(mapKey, templates, growth)
	return func(character backend.Character) ([]byte, error) {
			return admit(character.Profile)
		}, func(character backend.Character, actor netcode.ActorState) (json.RawMessage, error) {
			return checkpoint(character.Profile, actor)
		}
}

func describeExpedition(c *Catalog, _ Settings, declaration modeDeclaration, config netcode.RoomConfig) (backend.Mode, error) {
	layout := declaration.layout
	layout.Capacity = config.MaxPlayers
	initial, err := layout.RoomInitial()
	if err != nil {
		return backend.Mode{}, err
	}
	view, err := layout.View()
	if err != nil {
		return backend.Mode{}, err
	}
	if declaration.temporary {
		view.PreviewGuardDrop, view.NoGuardLootPreview = nil, nil
	}
	public, err := json.Marshal(view)
	if err != nil {
		return backend.Mode{}, err
	}
	admit, checkpoint := roomProgress(layout.Key, c.templates, c.growth)
	personalAdmission := game.PersonalPositionAdmission(c.templates, c.growth)
	actions := append(native.ExpeditionActions(layout.ProjectileSkills()), netcode.ActionRegistration{
		Kind: combat.SwitchFighterAction, Name: "switch-character", PayloadBytes: []int{1}})
	if layout.Home {
		actions = slices.DeleteFunc(actions, func(action netcode.ActionRegistration) bool { return action.Kind != combat.SwitchFighterAction })
	}
	signals := []string{combat.ActivitySignal, combat.ReviveInPlaceSignal, combat.EditFormationSignal}
	if layout.Dungeon != nil {
		actions = slices.DeleteFunc(actions, func(action netcode.ActionRegistration) bool { return action.Kind == native.ArenaRestart })
		signals = append(signals, combat.DungeonInteractSignal, combat.DungeonReturnSignal)
		checkpoint = nil
	} else {
		signals = append(signals, combat.GrowthSignal, combat.RelocatePlayerSignal)
		if !layout.Home {
			signals = append(signals, combat.CharacterRevivalEffectSignal)
		}
	}
	return backend.Mode{Name: layout.Name, Parent: layout.Parent, PublicMap: public,
		AdmissionData: admit, Checkpoint: checkpoint,
		PersonalWorld: true, PersonalAdmission: func(character backend.Character, point *backend.PersonalPosition) ([]byte, error) {
			return personalAdmission(character.Profile, point)
		},
		Options: netcode.RoomOptions{Initial: initial, Actions: actions,
			SignalNames: signals,
			StateGraphs: []*netcode.StateGraph{exploration.WorldObjectsGraphSchema()}}}, nil
}

func bindExpeditionEffects(mode *backend.Mode, declaration modeDeclaration, _ *backend.RewardQueue, effects *outbox.Journal) {
	bindWorldRewards(mode, declaration, effects)
}

func bindWorldRewards(mode *backend.Mode, declaration modeDeclaration, effects *outbox.Journal) {
	layout := declaration.layout
	if declaration.temporary && layout.HasWorldLoot() {
		copy := layout.WithoutWorldLoot()
		layout = &copy
	}
	mode.PendingRoomResults = func(room string) (bool, []netcode.Tick) { return game.PendingPersonalExpeditionResults(effects, room) }
	persistRefreshes := declaration.recordChanges && layout.TracksGuardDefeats()
	if persistRefreshes || layout.UsesWorldRank() || layout.HasGuardActivations() {
		mode.LoadPersonalRoomStart = func(ctx context.Context, tx *sql.Tx, world string, rate uint32) ([]byte, error) {
			return game.LoadExpeditionRoomStart(ctx, tx, world, layout, rate, persistRefreshes)
		}
	}
	if len(layout.WorldObjects) != 0 {
		mode.ProjectWorldState = func(ctx context.Context, db worlds.StateReader, world worlds.Snapshot) ([]byte, error) {
			return exploration.ProjectWorldMechanisms(ctx, db, world, layout)
		}
	}
	mode.PreparePersonalRoom = func(_ context.Context, personal backend.PersonalRoom, options netcode.RoomOptions) (netcode.RoomOptions, error) {
		var participants func() []string
		if !declaration.temporary && !layout.Home && layout.Dungeon == nil && layout.HasWorldLoot() {
			participants = personal.OtherMapParticipants
		}
		options.CommitEvents = game.PersonalExpeditionResults(personal.ResultSource(), effects.Submit, native.ArenaDefeatedEvent, combat.FirstGuardActor,
			layout, declaration.recordChanges, participants)
		options.SignalNames = append(slices.Clone(options.SignalNames), declaration.personalSignals...)
		if layout.HasGuardActivations() {
			options.SignalNames = append(options.SignalNames, exploration.GuardSpawnActivationSignal)
		}
		if len(layout.BossRewards) != 0 {
			options.SignalNames = append(options.SignalNames, exploration.BossRespawnSignal)
		}
		if options.Recovery != nil {
			options.Recovery.RetrySignals = len(options.SignalNames) != 0
			options.Recovery.ReadyToCapture = func() bool { return !effects.PendingScope(personal.RoomID) }
		}
		return options, nil
	}
	commitDefeats := game.GuardDropCommitter(effects.Submit, native.ArenaDefeatedEvent, layout)
	mode.Options.CommitEvents = commitDefeats
	if declaration.dungeon != nil {
		commitClear := dungeons.ClearCommitter(effects.Submit, mode.Key, declaration.dungeon)
		mode.Options.CommitEvents = func(ctx context.Context, events netcode.RoomEvents) error {
			if err := commitDefeats(ctx, events); err != nil {
				return err
			}
			return commitClear(ctx, events)
		}
	}
}

func describeSpatialExpedition(c *Catalog, _ Settings, declaration modeDeclaration, config netcode.RoomConfig) (backend.Mode, error) {
	layout := declaration.layout
	layout.Capacity = config.MaxPlayers
	initial, err := layout.RoomInitial()
	if err != nil {
		return backend.Mode{}, err
	}
	view, err := layout.View()
	if err != nil {
		return backend.Mode{}, err
	}
	public, err := json.Marshal(view)
	if err != nil {
		return backend.Mode{}, err
	}
	admit, checkpoint := roomProgress(layout.Key, c.templates, c.growth)
	personalAdmission := game.PersonalPositionAdmission(c.templates, c.growth)
	actions := native.SpatialExpeditionActions(layout)
	signals := []string{combat.ActivitySignal}
	if layout.UsesSpatialFormation() {
		actions = append(actions, netcode.ActionRegistration{Kind: combat.SwitchFighterAction, Name: "switch-character", PayloadBytes: []int{1}})
	}
	if layout.Dungeon != nil {
		signals = append(signals, combat.DungeonInteractSignal, combat.DungeonReturnSignal)
		checkpoint = nil
		if layout.Dungeon.Quest {
			signals = append(signals, combat.ReviveInPlaceSignal)
		}
	} else if layout.SpatialCampaign {
		signals = append(signals, combat.ReviveInPlaceSignal, combat.EditFormationSignal, combat.GrowthSignal,
			combat.RelocatePlayerSignal, combat.CharacterRevivalEffectSignal)
	}
	return backend.Mode{Name: layout.Name, Parent: layout.Parent, PublicMap: public, AdmissionData: admit, Checkpoint: checkpoint,
		PersonalWorld: layout.SpatialCampaign,
		PersonalAdmission: func(character backend.Character, point *backend.PersonalPosition) ([]byte, error) {
			return personalAdmission(character.Profile, point)
		},
		Options: netcode.RoomOptions{Initial: initial, Actions: actions, SignalNames: signals,
			VisibleActor: layout.SpatialActorsVisible, StateGraphs: []*netcode.StateGraph{exploration.WorldObjectsGraphSchema()}}}, nil
}
