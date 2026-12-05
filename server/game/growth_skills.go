package game

import (
	"context"
	"database/sql"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

var errSkillLevel = &httpapi.HTTPError{Status: http.StatusConflict, Code: "skill_level_max", Message: "this character skill is at its maximum level"}
var errSkillCharacterLevel = &httpapi.HTTPError{Status: http.StatusConflict, Code: "skill_character_level", Message: "the character has not reached the required level"}

func (s *Service) upgradeCharacterSkill(ctx context.Context, tx *sql.Tx, character characters.Profile, receipt, key string) (growthView, error) {
	template, _ := s.templates.Lookup(character.Template)
	index := slices.IndexFunc(template.SkillGrowth, func(spec roles.SkillGrowthSpec) bool { return spec.Key == key })
	if index < 0 {
		return growthView{}, postgres.ErrNotFound
	}
	skill := template.SkillGrowth[index]
	saved, err := roles.Read(character)
	if err != nil {
		return growthView{}, err
	}
	level := skill.Level(saved.Growth)
	if level == roles.MaxSkillLevel {
		return growthView{}, errSkillLevel
	}
	if saved.CurrentLevel() < roles.RequiredCharacterLevel(level) {
		return growthView{}, errSkillCharacterLevel
	}
	cost := template.SkillCosts[level-1]
	if _, err := spendGrowthBundle(ctx, tx, character, receipt, cost.Gold, cost.Materials); err != nil {
		return growthView{}, err
	}
	if saved.Growth.SkillLevels == nil {
		saved.Growth.SkillLevels = make(map[string]int)
	}
	saved.Growth.SkillLevels[key] = level + 1
	updated, err := roles.WriteGrowthTx(ctx, tx, character, saved.Growth)
	if err != nil {
		return growthView{}, err
	}
	return s.growthView(ctx, tx, updated)
}
