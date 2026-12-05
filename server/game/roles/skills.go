package roles

import (
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/leveling"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

const MaxSkillLevel = 10

var skillCharacterLevels = [...]int{1, 5, 10, 20, 30, 40, 50, 60, 70, 80}

type ExplorationSkillSpec struct {
	Key         string `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

func (c TemplateCatalog) ValidateMapSkills(layouts []exploration.Layout) error {
	for _, layout := range layouts {
		if !layout.Home {
			for _, spec := range c.entries {
				for _, skill := range spec.SkillGrowth {
					if !layout.DefinesCombatAction(skill.Action) {
						return fmt.Errorf("map %q template %q skill %q has no combat action %d", layout.Key, spec.Key, skill.Key, skill.Action)
					}
				}
			}
		}
		for _, node := range layout.CollectionNodes {
			if key := node.RequiresExplorationSkill; key != "" && !slices.ContainsFunc(c.entries, func(spec TemplateSpec) bool {
				return spec.ExplorationSkill.Key == key
			}) {
				return fmt.Errorf("map %q collection %q uses unknown exploration skill %q", layout.Key, node.Key, key)
			}
		}
	}
	return nil
}

func (c TemplateCatalog) ProjectileFlightLimit(skills exploration.RangedSkills) int {
	limit := skills.LiveFlightsFor(nil)
	for _, spec := range c.entries {
		limit = max(limit, skills.LiveFlightsFor(spec.ProjectileActions))
	}
	return limit
}

type SkillGrowthSpec struct {
	Key            string `json:"key"`
	Name           string `json:"name"`
	Action         uint32 `json:"action"`
	DamagePerLevel int32  `json:"damage_per_level"`
}

type SkillUpgradePrice struct {
	Materials []assets.ItemStack `json:"materials"`
	Gold      int64              `json:"gold"`
}

type SkillView struct {
	Key            string             `json:"key"`
	Name           string             `json:"name"`
	Action         uint32             `json:"action"`
	Level          int                `json:"level"`
	EffectiveLevel int                `json:"effective_level"`
	MaxLevel       int                `json:"max_level"`
	DamageBonus    int32              `json:"damage_bonus"`
	CharacterLevel int                `json:"required_character_level,omitempty"`
	Cost           *SkillUpgradePrice `json:"next_upgrade,omitempty"`
	Available      bool               `json:"available"`
}

func (spec *TemplateSpec) prepareSkills() error {
	if spec.ExplorationSkill == (ExplorationSkillSpec{}) {
		spec.ExplorationSkill = ExplorationSkillSpec{Key: "survey", Name: "勘察"}
	}
	if !keys.Valid(spec.ExplorationSkill.Key, 64) || !keys.ValidDisplayName(spec.ExplorationSkill.Name) ||
		len([]rune(spec.ExplorationSkill.Description)) > 512 {
		return postgres.ErrInvalid
	}
	if spec.SkillGrowth == nil {
		ultimate := uint32(exploration.BurstAction)
		for _, action := range spec.ProjectileActions {
			if action != exploration.OrdinaryArrowAction {
				ultimate = action
				break
			}
		}
		spec.SkillGrowth = []SkillGrowthSpec{
			{Key: "normal-attack", Name: "普通攻击", Action: combat.MeleeAction, DamagePerLevel: 1},
			{Key: "skill", Name: "战技", Action: exploration.OrdinaryArrowAction, DamagePerLevel: 2},
			{Key: "ultimate", Name: "大招", Action: ultimate, DamagePerLevel: 3},
		}
	}
	if len(spec.SkillGrowth) != 3 {
		return postgres.ErrInvalid
	}
	byKey, byAction := make(map[string]bool, 3), make(map[uint32]bool, 3)
	for _, skill := range spec.SkillGrowth {
		if !keys.Valid(skill.Key, 64) || !keys.ValidDisplayName(skill.Name) || byKey[skill.Key] || byAction[skill.Action] ||
			skill.Action != combat.MeleeAction && skill.Action < combat.MinProjectileAction || skill.DamagePerLevel < 0 || skill.DamagePerLevel > 1_000_000 {
			return postgres.ErrInvalid
		}
		byKey[skill.Key], byAction[skill.Action] = true, true
		if skill.Action >= combat.MinProjectileAction && !slices.Contains(spec.ProjectileActions, skill.Action) {
			spec.ProjectileActions = append(spec.ProjectileActions, skill.Action)
		}
	}
	slices.Sort(spec.ProjectileActions)
	if err := combat.ValidateProjectileActions(spec.ProjectileActions); err != nil {
		return err
	}
	if spec.SkillCosts == nil {
		spec.SkillCosts = make([]SkillUpgradePrice, MaxSkillLevel-1)
		for i := range spec.SkillCosts {
			spec.SkillCosts[i] = SkillUpgradePrice{Materials: []assets.ItemStack{{Key: "skill-manual", Quantity: int64(i + 1)}}, Gold: int64(5 * (i + 1))}
		}
	}
	if len(spec.SkillCosts) != MaxSkillLevel-1 {
		return postgres.ErrInvalid
	}
	for i, cost := range spec.SkillCosts {
		items, err := leveling.NormalizeCosts(cost.Materials)
		if err != nil || len(items) == 0 || cost.Gold < 1 || cost.Gold > 1_000_000 {
			return postgres.ErrInvalid
		}
		spec.SkillCosts[i].Materials = items
	}
	return nil
}

func (spec SkillGrowthSpec) Level(growth Growth) int {
	return max(1, growth.SkillLevels[spec.Key])
}

func (spec SkillGrowthSpec) effectiveLevel(growth Growth) int {
	return spec.Level(growth) + (growth.Refinement/2)*2
}

func (spec SkillGrowthSpec) damageBonus(level int) int32 {
	return int32(min(1_000_000, int64(level-1)*int64(spec.DamagePerLevel)))
}

func (spec TemplateSpec) AddSkillBonuses(profile *combat.PlayerProfile, growth Growth) {
	for _, skill := range spec.SkillGrowth {
		profile.AddActionDamage(skill.Action, skill.damageBonus(skill.effectiveLevel(growth)))
	}
}

func (spec TemplateSpec) SkillViews(saved Save, materials map[string]int64, gold uint64) []SkillView {
	result := make([]SkillView, 0, len(spec.SkillGrowth))
	for _, skill := range spec.SkillGrowth {
		level := skill.Level(saved.Growth)
		effective := skill.effectiveLevel(saved.Growth)
		row := SkillView{Key: skill.Key, Name: skill.Name, Action: skill.Action, Level: level, EffectiveLevel: effective,
			MaxLevel: MaxSkillLevel, DamageBonus: skill.damageBonus(effective)}
		if level < MaxSkillLevel && materials != nil {
			row.CharacterLevel = skillCharacterLevels[level]
			cost := spec.SkillCosts[level-1]
			row.Cost = &cost
			row.Available = saved.CurrentLevel() >= row.CharacterLevel && gold >= uint64(cost.Gold) &&
				!slices.ContainsFunc(cost.Materials, func(item assets.ItemStack) bool { return materials[item.Key] < item.Quantity })
		}
		result = append(result, row)
	}
	return result
}

func RequiredCharacterLevel(skillLevel int) int { return skillCharacterLevels[skillLevel] }
