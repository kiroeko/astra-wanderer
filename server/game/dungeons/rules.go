package dungeons

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

// Rule describes a disposable activity. Entrances belong to
// permanent maps, while the challenge uses its own independent map layout.
type Rule struct {
	Entrances          []Entrance                          `json:"entrances,omitempty"`
	Guards             []string                            `json:"guards,omitempty"`
	Interactions       []exploration.DungeonInteraction    `json:"interactions,omitempty"`
	Mechanisms         []exploration.DungeonMechanism      `json:"mechanisms,omitempty"`
	GuardProfiles      map[string]combat.FighterAttributes `json:"guard_profiles,omitempty"`
	StreamMap          bool                                `json:"stream_map,omitempty"`
	LoadSeconds        uint32                              `json:"load_seconds,omitempty"`
	TimeLimitSeconds   uint32                              `json:"time_limit_seconds,omitempty"`
	GuardHealthPercent uint32                              `json:"guard_health_percent,omitempty"`
	GuardDamagePercent uint32                              `json:"guard_damage_percent,omitempty"`
	Schedule           *Schedule                           `json:"schedule,omitempty"`
	Unlock             *Unlock                             `json:"unlock,omitempty"`
	Quota              *Quota                              `json:"quota,omitempty"`
	Lineup             *Lineup                             `json:"lineup,omitempty"`
	Reward             *Reward                             `json:"reward,omitempty"`
}

type Schedule struct {
	OpensAt      time.Time `json:"opens_at"`
	EndsAt       time.Time `json:"ends_at"`
	GraceSeconds uint32    `json:"grace_seconds,omitempty"`
}

func (schedule *Schedule) Allows(at time.Time) bool {
	return schedule == nil || !at.Before(schedule.OpensAt) && at.Before(schedule.EndsAt)
}

func (schedule *Schedule) CloseAt() time.Time {
	if schedule == nil {
		return time.Time{}
	}
	seconds := schedule.GraceSeconds
	if seconds == 0 {
		seconds = exploration.DungeonRewardSeconds
	}
	return schedule.EndsAt.Add(time.Duration(seconds) * time.Second)
}

type Unlock struct {
	Quest     string  `json:"quest,omitempty"`
	Objective string  `json:"objective,omitempty"`
	Entrance  string  `json:"entrance,omitempty"`
	Cost      *Assets `json:"cost,omitempty"`
}

type Quota struct {
	Count uint32 `json:"count"`
	Reset string `json:"reset,omitempty"`
}

func (d Rule) LoadTimeout() time.Duration {
	seconds := d.LoadSeconds
	if seconds == 0 {
		seconds = exploration.DefaultDungeonLoadSeconds
	}
	return time.Duration(seconds) * time.Second
}

type Entrance struct {
	Key      string        `json:"key"`
	Map      string        `json:"map"`
	Position spatial.Point `json:"position"`
	Radius   int32         `json:"radius"`
}

func (d *Rule) Clone() *Rule {
	if d == nil {
		return nil
	}
	copy := *d
	copy.Entrances = slices.Clone(d.Entrances)
	copy.Guards = slices.Clone(d.Guards)
	copy.Interactions = slices.Clone(d.Interactions)
	copy.Mechanisms = slices.Clone(d.Mechanisms)
	for i, mechanism := range copy.Mechanisms {
		if mechanism.TargetActive != nil {
			target := *mechanism.TargetActive
			copy.Mechanisms[i].TargetActive = &target
		}
	}
	copy.GuardProfiles = maps.Clone(d.GuardProfiles)
	for key, profile := range copy.GuardProfiles {
		copy.GuardProfiles[key] = profile.Clone()
	}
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

func (d Rule) Entrance(key string) (Entrance, bool) {
	for _, entrance := range d.Entrances {
		if entrance.Key == key {
			return entrance, true
		}
	}
	return Entrance{}, false
}

type CompileContent struct {
	Maps         map[string]*exploration.Layout
	Templates    roles.TemplateCatalog
	Inventory    assets.InventoryRules
	Permanent    func(string) bool
	QuestExists  func(string) bool
	HasObjective func(string) bool
}

// Compile validates the activity and builds its replayable simulation rules.
func (d Rule) Compile(layout *exploration.Layout, content CompileContent) (*exploration.Layout, error) {
	if d.Schedule != nil && (d.Schedule.OpensAt.IsZero() || !d.Schedule.EndsAt.After(d.Schedule.OpensAt)) {
		return nil, fmt.Errorf("a dungeon schedule requires an opening and a later ending time")
	}
	if d.Quota != nil && (d.Quota.Count == 0 || d.Quota.Reset != "" && d.Quota.Reset != "daily" &&
		d.Quota.Reset != "weekly" && (d.Quota.Reset != "event" || d.Schedule == nil)) {
		return nil, fmt.Errorf("invalid dungeon reward quota")
	}
	if err := d.Lineup.Validate(content.Templates, layout); err != nil {
		return nil, err
	}
	used := make(map[string]bool, len(d.Entrances))
	for _, entrance := range d.Entrances {
		source := content.Maps[entrance.Map]
		if !keys.Valid(entrance.Key, 48) || used[entrance.Key] || source == nil ||
			entrance.Radius < 1 || entrance.Radius > 5_000 || !source.ValidDungeonPosition(entrance.Position) {
			return nil, fmt.Errorf("invalid dungeon entrance %q on map %q", entrance.Key, entrance.Map)
		}
		used[entrance.Key] = true
		root := source.Key
		if source.Parent != "" {
			root = source.Parent
		}
		if !content.Permanent(root) {
			return nil, fmt.Errorf("dungeon entrance %q requires a permanent source map", entrance.Key)
		}
	}
	if d.Unlock != nil {
		unlock := d.Unlock
		if unlock.Quest != "" {
			if !content.QuestExists(unlock.Quest) || unlock.Objective != "" || unlock.Entrance != "" || unlock.Cost != nil {
				return nil, fmt.Errorf("invalid dungeon quest unlock %q", unlock.Quest)
			}
		} else if unlock.Objective != "" {
			if !content.HasObjective(unlock.Objective) ||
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
	if err := d.Reward.Validate(); err != nil {
		return nil, err
	}
	if grant := d.Reward.Grant.Item; grant.Quantity != 0 {
		if err := content.Inventory.ValidateReward(assets.RewardBundle{Items: []assets.ItemStack{grant}}); err != nil {
			return nil, fmt.Errorf("dungeon reward: %w", err)
		}
	}
	if layout != nil && !layout.ValidDungeonPosition(d.Reward.Point.Position) {
		return nil, fmt.Errorf("dungeon reward point must be in the playable area")
	}
	return d.compileChallenge(layout, false)
}

// CompileQuestDungeon uses the same challenge rules. The quest owns entry and rewards.
func (d Rule) CompileQuestDungeon(layout *exploration.Layout) (*exploration.Layout, error) {
	if len(d.Entrances) != 0 || d.Schedule != nil || d.Quota != nil || d.Unlock != nil || d.Lineup != nil || d.Reward != nil {
		return nil, fmt.Errorf("a quest dungeon takes challenge settings only")
	}
	return d.compileChallenge(layout, true)
}

func (d Rule) compileChallenge(layout *exploration.Layout, quest bool) (*exploration.Layout, error) {
	if layout == nil || layout.Parent != "" || layout.Home ||
		layout.HasWorldLoot() || len(layout.CriticalEncounters) != 0 || len(layout.CollectionNodes) != 0 ||
		len(layout.WorldObjects) != 0 || !quest && len(layout.RevivalPoints) != 0 || len(layout.Portals) != 0 ||
		len(layout.RecoveryHazards) != 0 || layout.TracksGuardDefeats() {
		return nil, fmt.Errorf("a dungeon requires an independent expedition map without open-world rewards or portals")
	}
	for _, percent := range []uint32{d.GuardHealthPercent, d.GuardDamagePercent} {
		if percent != 0 && (percent < 100 || percent > 100_000) {
			return nil, fmt.Errorf("dungeon guard strength must be between 100 and 100000 percent")
		}
	}
	compiled := *layout
	scenario := &exploration.DungeonScenario{StreamMap: d.StreamMap, LoadSeconds: uint32(d.LoadTimeout() / time.Second),
		TimeLimitSeconds: d.TimeLimitSeconds, Interactions: slices.Clone(d.Interactions), Mechanisms: slices.Clone(d.Mechanisms),
		GuardHealthPercent: d.GuardHealthPercent, GuardDamagePercent: d.GuardDamagePercent, Quest: quest}
	compiled.Dungeon = scenario
	compiled.ForbidCharacterSwitch = false
	compiled.EncounterScaling = nil
	if !d.StreamMap && layout.Spatial == nil {
		collision, err := compiled.CollisionCatalog()
		if err != nil {
			return nil, err
		}
		if err := collision.ForEachTile(compiled.Bounds, 0, func(exploration.CollisionTile) bool { return false }); err != nil {
			return nil, fmt.Errorf("dungeon needs stream_map for this map extent: %w", err)
		}
	}
	if err := d.compileObjectives(layout, scenario); err != nil {
		return nil, err
	}
	return &compiled, nil
}

func (d Rule) compileObjectives(layout *exploration.Layout, scenario *exploration.DungeonScenario) error {
	guardKeys := layout.DungeonGuardKeys()
	guardIDs := make(map[string]uint32, len(guardKeys))
	for i, key := range guardKeys {
		if key == "" {
			continue
		}
		if guardIDs[key] != 0 || !keys.Valid(key, 64) {
			return fmt.Errorf("invalid or duplicate dungeon guard key %q", key)
		}
		guardIDs[key] = uint32(i + 1)
	}
	if len(d.GuardProfiles) != 0 {
		scenario.GuardProfiles = make(map[uint32]combat.FighterAttributes, len(d.GuardProfiles))
		for key, profile := range d.GuardProfiles {
			id := guardIDs[key]
			combatProfile := combat.PlayerProfile{Attributes: profile}
			if id == 0 || profile == (combat.FighterAttributes{}) || combatProfile.Validate() != nil ||
				layout.Spatial != nil && profile.MoveSpeed != nil {
				return fmt.Errorf("invalid combat profile for dungeon guard %q", key)
			}
			scenario.GuardProfiles[id] = profile.Clone()
		}
	}
	if len(d.Interactions)+len(d.Mechanisms) != 0 {
		return d.validatePuzzle(layout)
	}
	if len(guardKeys) == 0 {
		return fmt.Errorf("a combat dungeon requires guard targets")
	}
	if len(d.Guards) == 0 {
		for i := range guardKeys {
			scenario.Targets = append(scenario.Targets, uint32(i+1))
		}
		return nil
	}
	for _, key := range d.Guards {
		id := guardIDs[key]
		if id == 0 || slices.Contains(scenario.Targets, id) {
			return fmt.Errorf("unknown or repeated dungeon guard %q", key)
		}
		scenario.Targets = append(scenario.Targets, id)
	}
	slices.Sort(scenario.Targets)
	return nil
}

func (d Rule) validatePuzzle(layout *exploration.Layout) error {
	if len(d.Guards) != 0 || len(d.Interactions) != 0 && len(d.Mechanisms) != 0 || len(d.Mechanisms) > 32 {
		return fmt.Errorf("choose one dungeon objective type: guard targets, ordered interactions or a set of at most 32 mechanisms")
	}
	seen := make(map[string]bool, len(d.Interactions)+len(d.Mechanisms))
	valid := func(interaction exploration.DungeonInteraction) bool {
		if !keys.Valid(interaction.Key, 48) || seen[interaction.Key] || interaction.Radius < 1 ||
			interaction.Radius > 5_000 || !layout.ValidDungeonPosition(interaction.Position) ||
			int(interaction.SwitchToSlot) > d.Lineup.Size() {
			return false
		}
		seen[interaction.Key] = true
		return true
	}
	for _, interaction := range d.Interactions {
		if !valid(interaction) {
			return fmt.Errorf("invalid dungeon interaction %q", interaction.Key)
		}
	}
	startsSolved := len(d.Mechanisms) != 0
	for _, mechanism := range d.Mechanisms {
		if !valid(mechanism.DungeonInteraction) {
			return fmt.Errorf("invalid dungeon mechanism %q", mechanism.Key)
		}
		startsSolved = startsSolved && mechanism.Satisfied(mechanism.StartsActive)
	}
	if startsSolved {
		return fmt.Errorf("dungeon mechanisms must start unsolved")
	}
	return nil
}

const RewardStation = "station"

type Reward struct {
	Delivery    string       `json:"delivery"`
	Grant       Assets       `json:"grant"`
	Cost        *Assets      `json:"cost,omitempty"`
	StaminaCost int64        `json:"stamina_cost,omitempty"`
	Point       *RewardPoint `json:"point,omitempty"`
}

type RewardPoint struct {
	Position spatial.Point `json:"position"`
	Radius   int32         `json:"radius"`
}

type Assets struct {
	Currencies assets.WalletAmounts `json:"currencies,omitempty"`
	Item       assets.ItemStack     `json:"item,omitzero"`
}

func (d *Assets) clone() *Assets {
	if d == nil {
		return nil
	}
	copy := *d
	copy.Currencies = maps.Clone(d.Currencies)
	return &copy
}

func (d *Reward) clone() *Reward {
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

func (d Reward) Validate() error {
	if d.StaminaCost < 0 || !assets.ValidBundle(d.Grant.Currencies, d.Grant.Item) ||
		d.Cost != nil && !assets.ValidBundle(d.Cost.Currencies, d.Cost.Item) {
		return fmt.Errorf("invalid dungeon reward or cost bundle")
	}
	if d.Delivery != RewardStation || d.Point == nil || d.Point.Radius < 1 || d.Point.Radius > 5_000 {
		return fmt.Errorf("a dungeon reward requires a station with a radius from 1 to 5000")
	}
	return nil
}

type Lineup struct {
	Slots       int      `json:"slots,omitempty"`
	Trials      []Trial  `json:"trials,omitempty"`
	LockedSlots []string `json:"locked_slots,omitempty"`
}

type Trial struct {
	Key      string          `json:"key"`
	Template string          `json:"template"`
	Profile  json.RawMessage `json:"profile"`
}

func (l *Lineup) Size() int {
	if l == nil || l.Slots == 0 {
		return combat.FormationSize
	}
	return l.Slots
}

func (l *Lineup) clone() *Lineup {
	if l == nil {
		return nil
	}
	copy := *l
	copy.Trials = slices.Clone(l.Trials)
	for i := range copy.Trials {
		copy.Trials[i].Profile = slices.Clone(l.Trials[i].Profile)
	}
	copy.LockedSlots = slices.Clone(l.LockedSlots)
	return &copy
}

func (l *Lineup) Validate(templates roles.TemplateCatalog, layout *exploration.Layout) error {
	if l == nil {
		return nil
	}
	if l.Size() < 1 || l.Size() > combat.FormationSize || len(l.LockedSlots) > l.Size() {
		return fmt.Errorf("invalid dungeon lineup size")
	}
	trials := make(map[string]bool, len(l.Trials))
	for _, trial := range l.Trials {
		_, templateKnown := templates.Lookup(trial.Template)
		if !keys.Valid(trial.Key, 48) || trials[trial.Key] || !templateKnown {
			return fmt.Errorf("invalid dungeon trial character %q", trial.Key)
		}
		profile, err := trial.CombatProfile()
		if err != nil {
			return err
		}
		for _, action := range profile.ProjectileActions {
			if !layout.DefinesCombatAction(action) {
				return fmt.Errorf("dungeon trial %q has no combat action %d on map %q", trial.Key, action, layout.Key)
			}
		}
		trials[trial.Key] = true
	}
	for _, key := range l.LockedSlots {
		if key == "" {
			continue
		}
		if !trials[key] {
			return fmt.Errorf("unknown or repeated locked trial character %q", key)
		}
		delete(trials, key)
	}
	return nil
}

func (l *Lineup) ProjectileFlightLimit(skills exploration.RangedSkills) (int, error) {
	if l == nil {
		return 0, nil
	}
	limit := 0
	for _, trial := range l.Trials {
		profile, err := trial.CombatProfile()
		if err != nil {
			return 0, err
		}
		limit = max(limit, skills.LiveFlightsFor(profile.ProjectileActions))
	}
	return limit, nil
}

func (trial Trial) CombatProfile() (combat.PlayerProfile, error) {
	var profile combat.PlayerProfile
	if err := json.Unmarshal(trial.Profile, &profile); err != nil || profile.Validate() != nil ||
		profile.Formation != nil || profile.Activity != nil || profile.Passage != nil ||
		profile.Spawn != nil || profile.SpawnY != 0 || profile.CampaignPrincipal != "" {
		return combat.PlayerProfile{}, fmt.Errorf("invalid dungeon trial profile %q", trial.Key)
	}
	profile.Campaign = true
	return profile, nil
}

func (l *Lineup) Trial(key string) (Trial, bool) {
	if l != nil {
		for _, trial := range l.Trials {
			if trial.Key == key {
				return trial, true
			}
		}
	}
	return Trial{}, false
}

func (l *Lineup) LockedTrial(index int) string {
	if l == nil || index >= len(l.LockedSlots) {
		return ""
	}
	return l.LockedSlots[index]
}
