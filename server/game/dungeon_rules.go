package game

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

// DungeonRule describes a disposable activity. Entrances belong to
// permanent maps, while the challenge uses its own independent map layout.
type DungeonRule struct {
	Entrances          []DungeonEntrance                `json:"entrances,omitempty"`
	Guards             []string                         `json:"guards,omitempty"`
	Interactions       []exploration.DungeonInteraction `json:"interactions,omitempty"`
	StreamMap          bool                             `json:"stream_map,omitempty"`
	LoadSeconds        uint32                           `json:"load_seconds,omitempty"`
	TimeLimitSeconds   uint32                           `json:"time_limit_seconds,omitempty"`
	GuardHealthPercent uint32                           `json:"guard_health_percent,omitempty"`
	GuardDamagePercent uint32                           `json:"guard_damage_percent,omitempty"`
	Schedule           *DungeonSchedule                 `json:"schedule,omitempty"`
	Unlock             *DungeonUnlock                   `json:"unlock,omitempty"`
	Quota              *DungeonQuota                    `json:"quota,omitempty"`
	Lineup             *DungeonLineup                   `json:"lineup,omitempty"`
	Reward             *DungeonReward                   `json:"reward"`
}

type DungeonSchedule struct {
	OpensAt      time.Time `json:"opens_at"`
	EndsAt       time.Time `json:"ends_at"`
	GraceSeconds uint32    `json:"grace_seconds,omitempty"`
}

func (schedule *DungeonSchedule) Allows(at time.Time) bool {
	return schedule == nil || !at.Before(schedule.OpensAt) && at.Before(schedule.EndsAt)
}

func (schedule *DungeonSchedule) CloseAt() time.Time {
	if schedule == nil {
		return time.Time{}
	}
	seconds := schedule.GraceSeconds
	if seconds == 0 {
		seconds = exploration.DungeonRewardSeconds
	}
	return schedule.EndsAt.Add(time.Duration(seconds) * time.Second)
}

type DungeonUnlock struct {
	Quest     string         `json:"quest,omitempty"`
	Objective string         `json:"objective,omitempty"`
	Entrance  string         `json:"entrance,omitempty"`
	Cost      *DungeonAssets `json:"cost,omitempty"`
}

type DungeonQuota struct {
	Count uint32 `json:"count"`
	Reset string `json:"reset,omitempty"`
}

func (d DungeonRule) LoadTimeout() time.Duration {
	seconds := d.LoadSeconds
	if seconds == 0 {
		seconds = exploration.DefaultDungeonLoadSeconds
	}
	return time.Duration(seconds) * time.Second
}

type DungeonEntrance struct {
	Key      string            `json:"key"`
	Map      string            `json:"map"`
	Position exploration.Point `json:"position"`
	Radius   int32             `json:"radius"`
}

func (d *DungeonRule) clone() *DungeonRule {
	if d == nil {
		return nil
	}
	copy := *d
	copy.Entrances = slices.Clone(d.Entrances)
	copy.Guards = slices.Clone(d.Guards)
	copy.Interactions = slices.Clone(d.Interactions)
	copy.Reward = d.Reward.clone()
	copy.Lineup = d.Lineup.clone()
	if d.Schedule != nil {
		schedule := *d.Schedule
		copy.Schedule = &schedule
	}
	if d.Quota != nil {
		quota := *d.Quota
		copy.Quota = &quota
	}
	if d.Unlock != nil {
		unlock := *d.Unlock
		unlock.Cost = d.Unlock.Cost.clone()
		copy.Unlock = &unlock
	}
	return &copy
}

func (d DungeonRule) Entrance(key string) (DungeonEntrance, bool) {
	for _, entrance := range d.Entrances {
		if entrance.Key == key {
			return entrance, true
		}
	}
	return DungeonEntrance{}, false
}

// Compile validates the activity and builds its replayable simulation rules.
func (d DungeonRule) Compile(layout *exploration.Layout, start PlayerStart, layouts map[string]*exploration.Layout, templates TemplateCatalog) (*exploration.Layout, error) {
	if layout == nil || layout.Spatial != nil || layout.Parent != "" || layout.Home ||
		layout.Drop != nil || len(layout.CriticalEncounters) != 0 || len(layout.CollectionNodes) != 0 ||
		len(layout.WorldObjects) != 0 || len(layout.RevivalPoints) != 0 || len(layout.Portals) != 0 ||
		layout.OrdinaryGuardRespawnSeconds != 0 {
		return nil, fmt.Errorf("a dungeon requires an independent expedition map without open-world rewards or portals")
	}
	if d.Schedule != nil && (d.Schedule.OpensAt.IsZero() || !d.Schedule.EndsAt.After(d.Schedule.OpensAt)) {
		return nil, fmt.Errorf("a dungeon schedule requires an opening and a later ending time")
	}
	for _, percent := range []uint32{d.GuardHealthPercent, d.GuardDamagePercent} {
		if percent != 0 && (percent < 100 || percent > 100_000) {
			return nil, fmt.Errorf("dungeon guard strength must be between 100 and 100000 percent")
		}
	}
	if d.Quota != nil && (d.Quota.Count == 0 || d.Quota.Reset != "" && d.Quota.Reset != "daily" &&
		d.Quota.Reset != "weekly" && (d.Quota.Reset != "event" || d.Schedule == nil)) {
		return nil, fmt.Errorf("invalid dungeon reward quota")
	}
	if err := d.Lineup.validate(templates); err != nil {
		return nil, err
	}
	used := make(map[string]bool, len(d.Entrances))
	for _, entrance := range d.Entrances {
		source := layouts[entrance.Map]
		if !keys.Valid(entrance.Key, 48) || used[entrance.Key] || source == nil || source.Spatial != nil ||
			entrance.Radius < 1 || entrance.Radius > 5_000 || !source.Walkable(entrance.Position) {
			return nil, fmt.Errorf("invalid dungeon entrance %q on map %q", entrance.Key, entrance.Map)
		}
		used[entrance.Key] = true
		root := source.Key
		if source.Parent != "" {
			root = source.Parent
		}
		if policy, exists := start.WorldPolicy(root); !exists || policy.Lifetime != WorldPermanent {
			return nil, fmt.Errorf("dungeon entrance %q requires a permanent source map", entrance.Key)
		}
	}
	if d.Unlock != nil {
		unlock := d.Unlock
		if unlock.Quest != "" {
			if _, exists := start.quests.find(unlock.Quest); !exists || unlock.Objective != "" || unlock.Entrance != "" || unlock.Cost != nil {
				return nil, fmt.Errorf("invalid dungeon quest unlock %q", unlock.Quest)
			}
		} else if unlock.Objective != "" {
			if !slices.ContainsFunc(start.objectives, func(objective ObjectiveDefinition) bool { return objective.Key == unlock.Objective }) ||
				unlock.Entrance != "" || unlock.Cost != nil {
				return nil, fmt.Errorf("invalid dungeon objective unlock %q", unlock.Objective)
			}
		} else if (unlock.Entrance == "" && unlock.Cost == nil) || (unlock.Entrance != "" && !used[unlock.Entrance]) ||
			(unlock.Cost != nil && !assets.ValidBundle(unlock.Cost.Currencies, unlock.Cost.Item)) {
			return nil, fmt.Errorf("invalid dungeon interaction or cost unlock")
		}
	}
	if d.Reward == nil {
		return nil, fmt.Errorf("a dungeon requires a reward point and reward template")
	}
	if err := d.Reward.validate(); err != nil {
		return nil, err
	}
	if !layout.Walkable(d.Reward.Point.Position) {
		return nil, fmt.Errorf("dungeon reward point must be walkable")
	}
	compiled := *layout
	scenario := &exploration.DungeonScenario{StreamMap: d.StreamMap, LoadSeconds: uint32(d.LoadTimeout() / time.Second),
		TimeLimitSeconds: d.TimeLimitSeconds, Interactions: slices.Clone(d.Interactions),
		GuardHealthPercent: d.GuardHealthPercent, GuardDamagePercent: d.GuardDamagePercent}
	compiled.Dungeon = scenario
	compiled.EncounterScaling = nil
	if !d.StreamMap {
		collision, err := compiled.CollisionCatalog()
		if err != nil {
			return nil, err
		}
		if err := collision.ForEachTile(compiled.Bounds, 0, func(exploration.CollisionTile) bool { return false }); err != nil {
			return nil, fmt.Errorf("dungeon needs stream_map for this map extent: %w", err)
		}
	}
	if len(d.Interactions) != 0 {
		if len(d.Guards) != 0 {
			return nil, fmt.Errorf("a dungeon must have guard targets or ordered interactions")
		}
		seen := make(map[string]bool, len(d.Interactions))
		for _, interaction := range d.Interactions {
			if !keys.Valid(interaction.Key, 48) || seen[interaction.Key] || interaction.Radius < 1 ||
				interaction.Radius > 5_000 || !layout.Walkable(interaction.Position) {
				return nil, fmt.Errorf("invalid dungeon interaction %q", interaction.Key)
			}
			seen[interaction.Key] = true
		}
	} else if len(layout.Guards) == 0 {
		return nil, fmt.Errorf("a combat dungeon requires guard targets")
	} else if len(d.Guards) == 0 {
		for i := range layout.Guards {
			scenario.Targets = append(scenario.Targets, uint32(i+1))
		}
	} else {
		for _, key := range d.Guards {
			index := slices.Index(layout.GuardSpawnKeys, key)
			if index < 0 || slices.Contains(scenario.Targets, uint32(index+1)) {
				return nil, fmt.Errorf("unknown or repeated dungeon guard %q", key)
			}
			scenario.Targets = append(scenario.Targets, uint32(index+1))
		}
		slices.Sort(scenario.Targets)
	}
	return &compiled, nil
}

const DungeonRewardStation = "station"

type DungeonReward struct {
	Delivery string              `json:"delivery"`
	Grant    DungeonAssets       `json:"grant"`
	Cost     *DungeonAssets      `json:"cost,omitempty"`
	Point    *DungeonRewardPoint `json:"point,omitempty"`
}

type DungeonRewardPoint struct {
	Position exploration.Point `json:"position"`
	Radius   int32             `json:"radius"`
}

type DungeonAssets struct {
	Currencies assets.WalletAmounts `json:"currencies,omitempty"`
	Item       assets.ItemStack     `json:"item,omitzero"`
}

func (d *DungeonAssets) clone() *DungeonAssets {
	if d == nil {
		return nil
	}
	copy := *d
	copy.Currencies = maps.Clone(d.Currencies)
	return &copy
}

func (d *DungeonReward) clone() *DungeonReward {
	if d == nil {
		return nil
	}
	copy := *d
	copy.Grant.Currencies = maps.Clone(d.Grant.Currencies)
	copy.Cost = d.Cost.clone()
	if d.Point != nil {
		point := *d.Point
		copy.Point = &point
	}
	return &copy
}

func (d DungeonReward) validate() error {
	if !assets.ValidBundle(d.Grant.Currencies, d.Grant.Item) ||
		d.Cost != nil && !assets.ValidBundle(d.Cost.Currencies, d.Cost.Item) {
		return fmt.Errorf("invalid dungeon reward or cost bundle")
	}
	if d.Delivery != DungeonRewardStation || d.Point == nil || d.Point.Radius < 1 || d.Point.Radius > 5_000 {
		return fmt.Errorf("a dungeon reward requires a station with a radius from 1 to 5000")
	}
	return nil
}

type DungeonLineup struct {
	Slots  int            `json:"slots,omitempty"`
	Trials []DungeonTrial `json:"trials,omitempty"`
	Fixed  []string       `json:"fixed,omitempty"`
}

type DungeonTrial struct {
	Key      string          `json:"key"`
	Template string          `json:"template"`
	Profile  json.RawMessage `json:"profile"`
}

func (l *DungeonLineup) size() int {
	if l == nil || l.Slots == 0 {
		return combat.FormationSize
	}
	return l.Slots
}

func (l *DungeonLineup) clone() *DungeonLineup {
	if l == nil {
		return nil
	}
	copy := *l
	copy.Trials = slices.Clone(l.Trials)
	for i := range copy.Trials {
		copy.Trials[i].Profile = slices.Clone(l.Trials[i].Profile)
	}
	copy.Fixed = slices.Clone(l.Fixed)
	return &copy
}

func (l *DungeonLineup) validate(templates TemplateCatalog) error {
	if l == nil {
		return nil
	}
	if l.size() < 1 || l.size() > combat.FormationSize || len(l.Fixed) > l.size() {
		return fmt.Errorf("invalid dungeon lineup size")
	}
	trials := make(map[string]bool, len(l.Trials))
	for _, trial := range l.Trials {
		_, templateKnown := templates.lookup(trial.Template)
		if !keys.Valid(trial.Key, 48) || trials[trial.Key] || !templateKnown {
			return fmt.Errorf("invalid dungeon trial character %q", trial.Key)
		}
		if _, err := trial.profile(); err != nil {
			return err
		}
		trials[trial.Key] = true
	}
	for _, key := range l.Fixed {
		if !trials[key] {
			return fmt.Errorf("unknown or repeated fixed trial character %q", key)
		}
		delete(trials, key)
	}
	return nil
}

func (trial DungeonTrial) profile() (combat.PlayerProfile, error) {
	var profile combat.PlayerProfile
	if err := json.Unmarshal(trial.Profile, &profile); err != nil || profile.Validate() != nil ||
		profile.Formation != nil || profile.Activity != nil || profile.Passage != nil ||
		profile.Spawn != nil || profile.SpawnY != 0 || profile.BeaconPrincipal != "" {
		return combat.PlayerProfile{}, fmt.Errorf("invalid dungeon trial profile %q", trial.Key)
	}
	profile.Campaign = true
	return profile, nil
}
