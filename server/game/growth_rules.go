package game

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

const maxRefinement = 6

type GrowthBonus struct {
	Health int32 `json:"max_health,omitempty"`
	Damage int32 `json:"attack_damage,omitempty"`
	Range  int32 `json:"attack_range,omitempty"`
	Speed  int32 `json:"move_units_per_tick,omitempty"`
	Ranged int32 `json:"ranged_damage,omitempty"`
}

func (b GrowthBonus) valid() bool {
	return min(b.Health, b.Damage, b.Range, b.Speed, b.Ranged) >= 0 && max(b.Health, b.Damage, b.Range, b.Speed, b.Ranged) <= 1_000_000
}

func (b GrowthBonus) plus(other GrowthBonus, multiplier int) GrowthBonus {
	add := func(value, increment int32) int32 {
		return int32(min(1_000_000, int64(value)+int64(increment)*int64(multiplier)))
	}
	return GrowthBonus{
		Health: add(b.Health, other.Health), Damage: add(b.Damage, other.Damage),
		Range: add(b.Range, other.Range), Speed: add(b.Speed, other.Speed), Ranged: add(b.Ranged, other.Ranged),
	}
}

type GrowthRules struct {
	CharacterPrices          map[int]GrowthPrices     `json:"character_prices"`
	LightConePrices          map[int]GrowthPrices     `json:"light_cone_prices"`
	RelicPrices              GrowthPrices             `json:"relic_prices"`
	BreakthroughPlayerLevels []int                    `json:"breakthrough_player_levels"`
	ExperienceMaterials      []ExperienceMaterialSpec `json:"experience_materials"`
	Equipment                []EquipmentSpec          `json:"equipment"`
	RelicSets                []RelicSetSpec           `json:"relic_sets"`
	DuplicateOverflow        DuplicateOverflowSpec    `json:"duplicate_overflow"`
	Affinity                 AffinityRules            `json:"affinity"`
}

type DuplicateOverflowSpec struct {
	DrawItem string `json:"draw_item"`
	Currency string `json:"currency"`
	Points   int64  `json:"points"`
}

func defaultBreakthroughCosts(key string) [][]assets.ItemStack {
	result := make([][]assets.ItemStack, growthStages)
	for i := range result {
		result[i] = []assets.ItemStack{{Key: key, Quantity: int64(i + 1)}}
	}
	return result
}

func DefaultGrowthRules() GrowthRules {
	cone := EquipmentSpec{Key: "trail-emblem", Name: "巡林徽章", Slot: lightConeSlot, Path: "vanguard", Rarity: 4, MaterialXP: 25,
		Cost: assets.ItemStack{Key: "forest-supply", Quantity: 1}, Bonus: GrowthBonus{Damage: 5}, PerLevel: GrowthBonus{Damage: 1},
		Breakthroughs: defaultBreakthroughCosts("cone-promotion"), Refinement: make([]RefinementPrice, maxRefinement)}
	for i := range cone.Refinement {
		cone.Refinement[i] = RefinementPrice{Gold: int64(10 * (i + 1)), Bonus: GrowthBonus{Damage: 1}}
	}
	rules := GrowthRules{
		CharacterPrices:          map[int]GrowthPrices{4: defaultGrowthPrices(100, 5, true), 5: defaultGrowthPrices(150, 8, true)},
		LightConePrices:          map[int]GrowthPrices{4: defaultGrowthPrices(75, 4, true), 5: defaultGrowthPrices(110, 6, true)},
		RelicPrices:              defaultGrowthPrices(75, 4, false),
		BreakthroughPlayerLevels: []int{5, 10, 20, 30, 40, 50, 55},
		ExperienceMaterials: []ExperienceMaterialSpec{
			{Key: "character-exp-small", Track: characterXPTrack, Experience: 25},
			{Key: "character-exp-large", Track: characterXPTrack, Experience: 100},
			{Key: "cone-exp-small", Track: string(assets.LightCone), Experience: 25},
			{Key: "cone-exp-large", Track: string(assets.LightCone), Experience: 100},
			{Key: "relic-exp-small", Track: string(assets.Relic), Experience: 25},
			{Key: "relic-exp-large", Track: string(assets.Relic), Experience: 100},
		},
		DuplicateOverflow: DuplicateOverflowSpec{DrawItem: "character-draw", Currency: "character-exchange", Points: 1},
		Affinity:          defaultAffinityRules(),
		Equipment:         []EquipmentSpec{cone},
	}
	for i, set := range []string{"ruins", "wayfarer"} {
		rules.RelicSets = append(rules.RelicSets, RelicSetSpec{Key: set,
			Two:  GrowthEffect{Attributes: GrowthBonus{Health: 10 + int32(i)*5}},
			Four: GrowthEffect{Attributes: GrowthBonus{Damage: 4 + int32(i)}}})
		for slot, key := range equipmentSlots[1:] {
			item, name := fmt.Sprintf("%s-relic-%d", set, slot+1), fmt.Sprintf("%s 圣物 %d", set, slot+1)
			if i == 0 && slot == 0 {
				item, name = "ruin-charm", "遗迹护符"
			}
			rules.Equipment = append(rules.Equipment, EquipmentSpec{Key: item, Name: name, Slot: key, MaterialXP: 25,
				Cost: assets.ItemStack{Key: "ruins-token", Quantity: 1}, Relic: &RelicSpec{Set: set,
					Main: []RelicAffix{
						{Key: "health", Weight: 1, Bonus: GrowthBonus{Health: 20}, PerLevel: GrowthBonus{Health: 2}},
						{Key: "attack", Weight: 1, Bonus: GrowthBonus{Damage: 2}, PerLevel: GrowthBonus{Damage: 1}},
					}, Minor: []RelicAffix{
						{Key: "health", Weight: 2, Bonus: GrowthBonus{Health: 5}},
						{Key: "attack", Weight: 1, Bonus: GrowthBonus{Damage: 1}},
					}}})
		}
	}
	return rules
}

// ResolveGrowthRules owns and validates the authored tables used by this release.
func ResolveGrowthRules(input *GrowthRules) (GrowthRules, error) {
	rules := DefaultGrowthRules()
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return GrowthRules{}, err
		}
		var authored GrowthRules
		if err := json.Unmarshal(data, &authored); err != nil {
			return GrowthRules{}, err
		}
		if authored.CharacterPrices != nil {
			rules.CharacterPrices = authored.CharacterPrices
		}
		if authored.LightConePrices != nil {
			rules.LightConePrices = authored.LightConePrices
		}
		if authored.RelicPrices.Levels != nil {
			rules.RelicPrices = authored.RelicPrices
		}
		if authored.BreakthroughPlayerLevels != nil {
			rules.BreakthroughPlayerLevels = authored.BreakthroughPlayerLevels
		}
		if authored.ExperienceMaterials != nil {
			rules.ExperienceMaterials = authored.ExperienceMaterials
		}
		if authored.Equipment != nil {
			rules.Equipment = authored.Equipment
		}
		if authored.RelicSets != nil {
			rules.RelicSets = authored.RelicSets
		}
		if authored.DuplicateOverflow != (DuplicateOverflowSpec{}) {
			rules.DuplicateOverflow = authored.DuplicateOverflow
		}
		if authored.Affinity.Thresholds != nil {
			rules.Affinity.Thresholds = authored.Affinity.Thresholds
		}
		if authored.Affinity.ExperiencePerKill != nil {
			rules.Affinity.ExperiencePerKill = authored.Affinity.ExperiencePerKill
		}
	}
	return rules, rules.Validate()
}

func (g GrowthRules) Validate() error {
	for _, rarity := range []int{4, 5} {
		if !g.CharacterPrices[rarity].valid(true) || !g.LightConePrices[rarity].valid(true) {
			return fmt.Errorf("invalid level or breakthrough prices for rarity %d", rarity)
		}
	}
	if len(g.CharacterPrices) != 2 || len(g.LightConePrices) != 2 || !g.RelicPrices.valid(false) ||
		len(g.BreakthroughPlayerLevels) != growthStages || !slices.IsSorted(g.BreakthroughPlayerLevels) {
		return errors.New("invalid growth price table or breakthrough gates")
	}
	for _, level := range g.BreakthroughPlayerLevels {
		if level < 1 || level > maxPlayerLevel {
			return errors.New("growth breakthrough requires an attainable player level")
		}
	}
	if overflow := g.DuplicateOverflow; !keys.Valid(overflow.DrawItem, 64) || !assets.ValidCurrency(overflow.Currency) ||
		overflow.Points < 1 || overflow.Points > assets.MaxWalletBalance {
		return errors.New("duplicate_overflow requires a draw item, currency, and positive points")
	}
	if err := validateExperienceMaterials(g.ExperienceMaterials); err != nil {
		return err
	}
	if !g.Affinity.valid() {
		return errors.New("invalid affinity thresholds or kill experience")
	}
	sets := make(map[string]bool, len(g.RelicSets))
	for _, set := range g.RelicSets {
		if !keys.Valid(set.Key, 64) || sets[set.Key] || !set.Two.valid() || !set.Four.valid() {
			return fmt.Errorf("invalid or duplicate relic set %q", set.Key)
		}
		sets[set.Key] = true
	}
	seen := make(map[string]bool, len(g.Equipment))
	for _, item := range g.Equipment {
		if !item.valid() || seen[item.Key] || item.Relic != nil && !sets[item.Relic.Set] {
			return fmt.Errorf("invalid or duplicate equipment %q", item.Key)
		}
		seen[item.Key] = true
	}
	return nil
}

func validGrowthCost(cost assets.ItemStack) bool {
	return keys.Valid(cost.Key, 64) && cost.Quantity >= 1 && cost.Quantity <= 1_000_000
}

func (g GrowthRules) materials(track string) []ExperienceMaterialSpec {
	var result []ExperienceMaterialSpec
	for _, material := range g.ExperienceMaterials {
		if material.Track == track {
			result = append(result, material)
		}
	}
	return result
}

func (g GrowthRules) equipmentPrices(spec EquipmentSpec) GrowthPrices {
	if spec.Relic != nil {
		return g.RelicPrices
	}
	return g.LightConePrices[spec.Rarity]
}

type characterGrowth struct {
	Refinement            int                         `json:"constellation_rank,omitempty"`
	DuplicateAcquisitions int64                       `json:"duplicate_acquisitions,omitempty"`
	Equipment             map[string]string           `json:"equipment,omitempty"`
	Owned                 map[string]assets.Equipment `json:"-"`
	SkillLevels           map[string]int              `json:"skill_levels,omitempty"`
}

func (g characterGrowth) copiesReceived() int64 { return 1 + g.DuplicateAcquisitions }

type growthSave struct {
	Level        *int                               `json:"level"`
	Attributes   combat.FighterAttributes           `json:"attributes"`
	Positions    map[string]netcode.SpatialPosition `json:"positions"`
	Experience   int64                              `json:"experience"`
	Breakthrough int                                `json:"breakthrough"`
	Growth       characterGrowth                    `json:"growth"`
}

func (s growthSave) level() int {
	if s.Level != nil {
		return *s.Level
	}
	return 1
}

func (s growthSave) progress() levelGrowth {
	return levelGrowth{Level: s.level(), Breakthrough: s.Breakthrough, Experience: s.Experience}
}

func (g GrowthRules) profile(saved growthSave, template TemplateSpec) (combat.PlayerProfile, error) {
	attributes := saved.Attributes.Effective()
	var bonus GrowthBonus
	if len(template.LevelAttributes) != 0 {
		attributes = template.LevelAttributes[saved.level()-1].Effective()
		bonus = GrowthBonus{}
	} else {
		bonus = GrowthBonus{}.plus(template.LevelGrowth, saved.level()-1)
	}
	profile := combat.PlayerProfile{Element: combat.ElementFromName(template.Element)}
	addEffect := func(effect GrowthEffect) {
		bonus = bonus.plus(effect.Attributes, 1)
		for action, damage := range effect.ActionDamage {
			if action == combat.MeleeAction || slices.Contains(template.ProjectileActions, action) {
				profile.AddActionDamage(action, damage)
			}
		}
	}
	for _, rank := range template.Constellations[:min(saved.Growth.Refinement, len(template.Constellations))] {
		addEffect(rank)
	}
	sets := make(map[string]int)
	for _, slot := range equipmentSlots {
		id := saved.Growth.Equipment[slot]
		if id == "" {
			continue
		}
		owned, held := saved.Growth.Owned[id]
		if !held {
			return combat.PlayerProfile{}, fmt.Errorf("missing equipped item %q", id)
		}
		spec, found := g.equipment(owned.Item)
		if !found || spec.Slot != slot || !spec.fits(template) {
			return combat.PlayerProfile{}, fmt.Errorf("invalid equipped item %q", id)
		}
		state, err := gearProgress(owned, spec)
		if err != nil {
			return combat.PlayerProfile{}, err
		}
		bonus = bonus.plus(spec.Bonus.plus(spec.PerLevel, owned.Level-1), 1)
		if spec.Relic != nil {
			main, minor := relicAffixes(*state.Relic, id, owned.Level)
			for _, affix := range append(main, minor...) {
				bonus = bonus.plus(affix.Bonus, 1)
			}
			sets[state.Relic.Set]++
		}
		for _, rank := range spec.Refinement[:state.Refinement] {
			bonus = bonus.plus(rank.Bonus, 1)
			addEffect(rank.Passive)
		}
	}
	for _, set := range g.RelicSets {
		if sets[set.Key] >= 2 {
			addEffect(set.Two)
		}
		if sets[set.Key] >= 4 {
			addEffect(set.Four)
		}
	}
	health, damage := min(1_000_000, *attributes.MaxHealth+bonus.Health), min(1_000_000, *attributes.Damage+bonus.Damage)
	speed, reach := min(2_000, *attributes.MoveSpeed+bonus.Speed), min(1_000_000, *attributes.Range+bonus.Range)
	profile.Attributes = combat.FighterAttributes{MaxHealth: &health, Damage: &damage, MoveSpeed: &speed, Range: &reach}
	profile.RangedDamageBonus = min(1_000_000, bonus.Damage+bonus.Ranged)
	template.addSkillBonuses(&profile, saved.Growth)
	return profile, nil
}

func (g GrowthRules) equipment(key string) (EquipmentSpec, bool) {
	index := slices.IndexFunc(g.Equipment, func(item EquipmentSpec) bool { return item.Key == key })
	if index < 0 {
		return EquipmentSpec{}, false
	}
	return g.Equipment[index], true
}

func readGrowthSave(character characters.Profile) (growthSave, error) {
	return parseCharacterSave(character.Save.Data)
}

// Only the fields used by gameplay are decoded. Writers retain the original
// JSON and replace the fields owned by the operation.
func parseCharacterSave(data json.RawMessage) (growthSave, error) {
	var saved growthSave
	if err := json.Unmarshal(data, &saved); err != nil {
		return growthSave{}, err
	}
	progress := saved.progress()
	if !progress.valid(progress.limit()) || progress.Level < progress.Breakthrough*growthLevelStep {
		return growthSave{}, errors.New("invalid character level or experience")
	}
	growth := saved.Growth
	if growth.DuplicateAcquisitions < 0 || growth.DuplicateAcquisitions >= math.MaxInt64 || growth.Refinement < 0 ||
		growth.Refinement > maxRefinement || int64(growth.Refinement) > growth.DuplicateAcquisitions {
		return growthSave{}, errors.New("invalid character duplicate acquisitions or constellation rank")
	}
	if err := growth.validateEquipment(); err != nil {
		return growthSave{}, err
	}
	for key, level := range growth.SkillLevels {
		if !keys.Valid(key, 64) || level < 2 || level > maxSkillGrowthLevel {
			return growthSave{}, errors.New("invalid saved skill level")
		}
	}
	if err := (combat.PlayerProfile{Attributes: saved.Attributes}).Validate(); err != nil {
		return growthSave{}, err
	}
	return saved, nil
}
