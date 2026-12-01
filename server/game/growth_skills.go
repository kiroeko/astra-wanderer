package game

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

var errSkillLevel = &httpapi.HTTPError{Status: http.StatusConflict, Code: "skill_level_max", Message: "this character skill is at its maximum level"}

type SkillGrowthSpec struct {
	Key            string           `json:"key"`
	Name           string           `json:"name"`
	Action         uint32           `json:"action"`
	MaxLevel       int              `json:"max_level"`
	Cost           assets.ItemStack `json:"cost"`
	DamagePerLevel int32            `json:"damage_per_level"`
}

type growthSkill struct {
	Key         string           `json:"key"`
	Name        string           `json:"name"`
	Action      uint32           `json:"action"`
	Level       int              `json:"level"`
	MaxLevel    int              `json:"max_level"`
	DamageBonus int32            `json:"damage_bonus"`
	Cost        assets.ItemStack `json:"cost"`
	Available   bool             `json:"available"`
}

func validateSkillGrowth(skills []SkillGrowthSpec) error {
	if len(skills) > combat.MaxProjectileActions+1 {
		return fmt.Errorf("too many skills for one character template")
	}
	byKey, byAction := make(map[string]bool, len(skills)), make(map[uint32]bool, len(skills))
	for _, skill := range skills {
		if !keys.Valid(skill.Key, 64) || !keys.ValidDisplayName(skill.Name) || byKey[skill.Key] || byAction[skill.Action] ||
			skill.Action != combat.MeleeAction && skill.Action < combat.MinProjectileAction ||
			skill.MaxLevel < 2 || skill.MaxLevel > 10_000 || skill.DamagePerLevel < 1 || skill.DamagePerLevel > 1_000_000 ||
			!validGrowthCost(skill.Cost) {
			return fmt.Errorf("invalid or duplicate skill %q", skill.Key)
		}
		byKey[skill.Key], byAction[skill.Action] = true, true
	}
	return nil
}

func (spec SkillGrowthSpec) level(growth characterGrowth) int {
	return min(spec.MaxLevel, max(1, growth.SkillLevels[spec.Key]))
}

func (spec SkillGrowthSpec) damageBonus(level int) int32 {
	return int32(min(1_000_000, int64(level-1)*int64(spec.DamagePerLevel)))
}

func (spec TemplateSpec) addSkillBonuses(profile *combat.PlayerProfile, growth characterGrowth) {
	for _, skill := range spec.SkillGrowth {
		bonus := skill.damageBonus(skill.level(growth))
		if bonus == 0 {
			continue
		}
		if skill.Action == combat.MeleeAction {
			updated := min(1_000_000, *profile.Attributes.Damage+bonus)
			profile.Attributes.Damage = &updated
			continue
		}
		if profile.ProjectileDamageBonus == nil {
			profile.ProjectileDamageBonus = make(map[uint32]int32)
		}
		profile.ProjectileDamageBonus[skill.Action] = bonus
	}
}

func (spec TemplateSpec) skillGrowthView(growth characterGrowth, materials map[string]int64) []growthSkill {
	result := make([]growthSkill, 0, len(spec.SkillGrowth))
	for _, skill := range spec.SkillGrowth {
		level := skill.level(growth)
		result = append(result, growthSkill{Key: skill.Key, Name: skill.Name, Action: skill.Action, Level: level,
			MaxLevel: skill.MaxLevel, DamageBonus: skill.damageBonus(level), Cost: skill.Cost,
			Available: level < skill.MaxLevel && materials[skill.Cost.Key] >= skill.Cost.Quantity})
	}
	return result
}

func (s *Service) upgradeCharacterSkill(ctx context.Context, tx *sql.Tx, character characters.Profile, receipt, key string) (growthView, error) {
	template, _ := s.templates.lookup(character.Template)
	index := slices.IndexFunc(template.SkillGrowth, func(spec SkillGrowthSpec) bool { return spec.Key == key })
	if index < 0 {
		return growthView{}, postgres.ErrNotFound
	}
	skill := template.SkillGrowth[index]
	saved, err := readGrowthSave(character)
	if err != nil {
		return growthView{}, err
	}
	level := skill.level(saved.Growth)
	if level == skill.MaxLevel {
		return growthView{}, errSkillLevel
	}
	if _, err := spendGrowthMaterial(ctx, tx, character, receipt, skill.Cost); err != nil {
		return growthView{}, err
	}
	if saved.Growth.SkillLevels == nil {
		saved.Growth.SkillLevels = make(map[string]int)
	}
	saved.Growth.SkillLevels[key] = level + 1
	updated, err := writeGrowthSave(ctx, tx, character, saved.Growth)
	if err != nil {
		return growthView{}, err
	}
	return s.growthView(ctx, tx, updated, "")
}
