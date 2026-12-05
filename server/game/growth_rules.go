package game

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/equipment"
	"github.com/kiroeko/astra-wanderer/server/game/leveling"
	"github.com/kiroeko/astra-wanderer/server/game/progression"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

type GrowthRules struct {
	CharacterPrices          map[int]leveling.Prices     `json:"character_prices"`
	LightConePrices          map[int]leveling.Prices     `json:"light_cone_prices"`
	RelicPrices              leveling.Prices             `json:"relic_prices"`
	BreakthroughPlayerLevels []int                       `json:"breakthrough_player_levels"`
	ExperienceMaterials      []leveling.Material         `json:"experience_materials"`
	Equipment                []equipment.Spec            `json:"equipment"`
	RelicSets                []equipment.RelicSet        `json:"relic_sets"`
	DuplicateOverflow        roles.DuplicateOverflowSpec `json:"duplicate_overflow"`
	Affinity                 roles.AffinityRules         `json:"affinity"`
}

func DefaultGrowthRules() GrowthRules {
	cone := equipment.Spec{Key: "trail-emblem", Name: "巡林徽章", Slot: equipment.LightConeSlot, Path: "vanguard", Rarity: 4, MaterialXP: 25,
		Cost: assets.ItemStack{Key: "forest-supply", Quantity: 1}, Bonus: combat.GrowthBonus{Damage: 5}, PerLevel: combat.GrowthBonus{Damage: 1},
		Breakthroughs: leveling.DefaultBreakthroughCosts("cone-promotion"), Refinement: make([]equipment.RefinementPrice, equipment.MaxRefinement)}
	for i := range cone.Refinement {
		cone.Refinement[i] = equipment.RefinementPrice{Gold: int64(10 * (i + 1)), Bonus: combat.GrowthBonus{Damage: 1}}
	}
	rules := GrowthRules{
		CharacterPrices:          map[int]leveling.Prices{4: leveling.DefaultPrices(100, 5, true), 5: leveling.DefaultPrices(150, 8, true)},
		LightConePrices:          map[int]leveling.Prices{4: leveling.DefaultPrices(75, 4, true), 5: leveling.DefaultPrices(110, 6, true)},
		RelicPrices:              leveling.DefaultPrices(75, 4, false),
		BreakthroughPlayerLevels: []int{5, 10, 20, 30, 40, 50, 55},
		ExperienceMaterials: []leveling.Material{
			{Key: "character-exp-small", Track: leveling.CharacterTrack, Experience: 25},
			{Key: "character-exp-large", Track: leveling.CharacterTrack, Experience: 100},
			{Key: "cone-exp-small", Track: string(assets.LightCone), Experience: 25},
			{Key: "cone-exp-large", Track: string(assets.LightCone), Experience: 100},
			{Key: "relic-exp-small", Track: string(assets.Relic), Experience: 25},
			{Key: "relic-exp-large", Track: string(assets.Relic), Experience: 100},
		},
		DuplicateOverflow: roles.DuplicateOverflowSpec{DrawItem: "character-draw", Currency: "character-exchange", Points: 1},
		Affinity:          roles.DefaultAffinityRules(),
		Equipment:         []equipment.Spec{cone},
	}
	for i, set := range []string{"ruins", "wayfarer"} {
		rules.RelicSets = append(rules.RelicSets, equipment.RelicSet{Key: set,
			Two:  combat.GrowthEffect{Attributes: combat.GrowthBonus{Health: 10 + int32(i)*5}},
			Four: combat.GrowthEffect{Attributes: combat.GrowthBonus{Damage: 4 + int32(i)}}})
		slots := equipment.SlotKeys()
		for slot, key := range slots[1:] {
			item, name := fmt.Sprintf("%s-relic-%d", set, slot+1), fmt.Sprintf("%s 圣物 %d", set, slot+1)
			if i == 0 && slot == 0 {
				item, name = "ruin-charm", "遗迹护符"
			}
			rules.Equipment = append(rules.Equipment, equipment.Spec{Key: item, Name: name, Slot: key, MaterialXP: 25,
				Cost: assets.ItemStack{Key: "ruins-token", Quantity: 1}, Relic: &equipment.RelicSpec{Set: set,
					Main: []equipment.Affix{
						{Key: "health", Weight: 1, Bonus: combat.GrowthBonus{Health: 20}, PerLevel: combat.GrowthBonus{Health: 2}},
						{Key: "attack", Weight: 1, Bonus: combat.GrowthBonus{Damage: 2}, PerLevel: combat.GrowthBonus{Damage: 1}},
					}, Minor: []equipment.Affix{
						{Key: "health", Weight: 2, Bonus: combat.GrowthBonus{Health: 5}},
						{Key: "attack", Weight: 1, Bonus: combat.GrowthBonus{Damage: 1}},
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
		if authored.DuplicateOverflow != (roles.DuplicateOverflowSpec{}) {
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
		if !g.CharacterPrices[rarity].Valid(true) || !g.LightConePrices[rarity].Valid(true) {
			return fmt.Errorf("invalid level or breakthrough prices for rarity %d", rarity)
		}
	}
	if len(g.CharacterPrices) != 2 || len(g.LightConePrices) != 2 || !g.RelicPrices.Valid(false) ||
		len(g.BreakthroughPlayerLevels) != leveling.Stages || !slices.IsSorted(g.BreakthroughPlayerLevels) {
		return errors.New("invalid growth price table or breakthrough gates")
	}
	for _, level := range g.BreakthroughPlayerLevels {
		if level < 1 || level > progression.MaxPlayerLevel {
			return errors.New("growth breakthrough requires an attainable player level")
		}
	}
	if overflow := g.DuplicateOverflow; !keys.Valid(overflow.DrawItem, 64) || !assets.ValidCurrency(overflow.Currency) ||
		overflow.Points < 1 || overflow.Points > assets.MaxWalletBalance {
		return errors.New("duplicate_overflow requires a draw item, currency, and positive points")
	}
	if err := leveling.ValidateMaterials(g.ExperienceMaterials); err != nil {
		return err
	}
	if !g.Affinity.Valid() {
		return errors.New("invalid affinity thresholds or kill experience")
	}
	sets := make(map[string]bool, len(g.RelicSets))
	for _, set := range g.RelicSets {
		if !keys.Valid(set.Key, 64) || sets[set.Key] || !set.Two.Valid() || !set.Four.Valid() {
			return fmt.Errorf("invalid or duplicate relic set %q", set.Key)
		}
		sets[set.Key] = true
	}
	seen := make(map[string]bool, len(g.Equipment))
	for _, item := range g.Equipment {
		if !item.Valid() || seen[item.Key] || item.Relic != nil && !sets[item.Relic.Set] {
			return fmt.Errorf("invalid or duplicate equipment %q", item.Key)
		}
		seen[item.Key] = true
	}
	return nil
}

func (g GrowthRules) materials(track string) []leveling.Material {
	var result []leveling.Material
	for _, material := range g.ExperienceMaterials {
		if material.Track == track {
			result = append(result, material)
		}
	}
	return result
}

func (g GrowthRules) equipmentPrices(spec equipment.Spec) leveling.Prices {
	if spec.Relic != nil {
		return g.RelicPrices
	}
	return g.LightConePrices[spec.Rarity]
}

func (g GrowthRules) profile(saved roles.Save, template roles.TemplateSpec) (combat.PlayerProfile, error) {
	attributes := saved.Attributes.Effective()
	var bonus combat.GrowthBonus
	if len(template.LevelAttributes) != 0 {
		attributes = template.LevelAttributes[saved.CurrentLevel()-1].Effective()
		bonus = combat.GrowthBonus{}
	} else {
		bonus = combat.GrowthBonus{}.Plus(template.LevelGrowth, saved.CurrentLevel()-1)
	}
	profile := combat.PlayerProfile{Element: combat.ElementFromName(template.Element)}
	addEffect := func(effect combat.GrowthEffect) {
		bonus = bonus.Plus(effect.Attributes, 1)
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
	for _, slot := range equipment.SlotKeys() {
		id := saved.Growth.Equipment[slot]
		if id == "" {
			continue
		}
		owned, held := saved.Growth.Owned[id]
		if !held {
			return combat.PlayerProfile{}, fmt.Errorf("missing equipped item %q", id)
		}
		spec, found := g.equipment(owned.Item)
		if !found || spec.Slot != slot || !spec.Fits(template.Path) {
			return combat.PlayerProfile{}, fmt.Errorf("invalid equipped item %q", id)
		}
		state, err := equipment.Decode(owned, spec)
		if err != nil {
			return combat.PlayerProfile{}, err
		}
		bonus = bonus.Plus(spec.Bonus.Plus(spec.PerLevel, owned.Level-1), 1)
		if spec.Relic != nil {
			main, minor := equipment.RollAffixes(*state.Relic, id, owned.Level)
			for _, affix := range append(main, minor...) {
				bonus = bonus.Plus(affix.Bonus, 1)
			}
			sets[state.Relic.Set]++
		}
		for _, rank := range spec.Refinement[:state.Refinement] {
			bonus = bonus.Plus(rank.Bonus, 1)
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
	template.AddSkillBonuses(&profile, saved.Growth)
	return profile, nil
}

func (g GrowthRules) equipment(key string) (equipment.Spec, bool) {
	index := slices.IndexFunc(g.Equipment, func(item equipment.Spec) bool { return item.Key == key })
	if index < 0 {
		return equipment.Spec{}, false
	}
	return g.Equipment[index], true
}
