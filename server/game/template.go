package game

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

type TemplateSpec struct {
	Key                   string               `json:"key"`
	Name                  string               `json:"name"`
	Initial               json.RawMessage      `json:"initial"`
	ProjectileActions     []uint32             `json:"projectile_actions,omitempty"`
	UnlockCost            *assets.ItemStack    `json:"unlock_cost,omitempty"`
	RequiresAcquisition   bool                 `json:"requires_acquisition,omitempty"`
	ConstellationMaterial string               `json:"constellation_material,omitempty"`
	SkillGrowth           []SkillGrowthSpec    `json:"skill_growth,omitempty"`
	Revival               combat.RevivalSkills `json:"revival,omitzero"`
}

// TemplateCatalog owns the validated startup definitions and never exposes its
// backing slices or the authored save documents.
type TemplateCatalog struct {
	entries []TemplateSpec
	byKey   map[string]int
}

func NewTemplateCatalog(specs []TemplateSpec) (TemplateCatalog, error) {
	if len(specs) == 0 {
		return TemplateCatalog{}, errors.New("must offer at least one template")
	}
	result := TemplateCatalog{entries: make([]TemplateSpec, 0, len(specs)), byKey: make(map[string]int, len(specs))}
	materials := make(map[string]bool, len(specs))
	starter := false
	for i, spec := range specs {
		if err := spec.public().Validate(); err != nil {
			return TemplateCatalog{}, fmt.Errorf("[%d]: %w", i, err)
		}
		initial, err := parseCharacterSave(spec.Initial)
		if err != nil {
			return TemplateCatalog{}, fmt.Errorf("[%d].initial: %w", i, err)
		}
		if initial.level() != 1 || initial.Experience != 0 || initial.Growth.DuplicateAcquisitions != 0 || len(initial.Growth.SkillLevels) > 0 {
			return TemplateCatalog{}, fmt.Errorf("[%d].initial: a newly acquired character and its skills start at level 1 with no experience or duplicates", i)
		}
		if _, found := result.byKey[spec.Key]; found {
			return TemplateCatalog{}, fmt.Errorf("[%d]: duplicate key", i)
		}
		spec = spec.clone()
		slices.Sort(spec.ProjectileActions)
		if err := combat.ValidateProjectileActions(spec.ProjectileActions); err != nil {
			return TemplateCatalog{}, fmt.Errorf("[%d].projectile_actions: %w", i, err)
		}
		if err := validateSkillGrowth(spec.SkillGrowth); err != nil {
			return TemplateCatalog{}, fmt.Errorf("[%d].skill_growth: %w", i, err)
		}
		if err := spec.Revival.Validate(); err != nil {
			return TemplateCatalog{}, fmt.Errorf("[%d].revival: %w", i, err)
		}
		if spec.UnlockCost != nil && !validGrowthCost(*spec.UnlockCost) {
			return TemplateCatalog{}, fmt.Errorf("[%d].unlock_cost: invalid material cost", i)
		}
		if spec.UnlockCost != nil && spec.ConstellationMaterial == "" {
			spec.ConstellationMaterial = "constellation." + spec.Key
		}
		if material := spec.ConstellationMaterial; material != "" {
			if !keys.Valid(material, 64) || materials[material] {
				return TemplateCatalog{}, fmt.Errorf("[%d].constellation_material: invalid or shared item key", i)
			}
			materials[material] = true
		}
		starter = starter || !spec.public().RequiresAcquisition
		result.byKey[spec.Key] = len(result.entries)
		result.entries = append(result.entries, spec)
	}
	if !starter {
		return TemplateCatalog{}, errors.New("must offer a starter without an unlock cost")
	}
	return result, nil
}

func (c TemplateCatalog) ValidateAcquisitionRewards(overflow DuplicateOverflowSpec) error {
	for _, spec := range c.entries {
		if spec.ConstellationMaterial == overflow.DrawItem || spec.UnlockCost != nil && spec.UnlockCost.Key == overflow.DrawItem {
			return fmt.Errorf("template %q: the draw refund item must be distinct from the constellation material and unlock cost", spec.Key)
		}
		if spec.UnlockCost != nil && spec.UnlockCost.Key == spec.ConstellationMaterial {
			return fmt.Errorf("template %q: the constellation material must be distinct from the unlock cost", spec.Key)
		}
	}
	return nil
}

func (s TemplateSpec) clone() TemplateSpec {
	s.Initial = slices.Clone(s.Initial)
	s.ProjectileActions = slices.Clone(s.ProjectileActions)
	s.SkillGrowth = slices.Clone(s.SkillGrowth)
	if s.UnlockCost != nil {
		cost := *s.UnlockCost
		s.UnlockCost = &cost
	}
	return s
}

func (s TemplateSpec) public() characters.Template {
	return characters.Template{Key: s.Key, Name: s.Name, Initial: s.Initial, RequiresAcquisition: s.RequiresAcquisition || s.UnlockCost != nil}
}

func (c TemplateCatalog) Public() []characters.Template {
	result := make([]characters.Template, 0, len(c.entries))
	for _, spec := range c.entries {
		spec.Initial = slices.Clone(spec.Initial)
		result = append(result, spec.public())
	}
	return result
}

func (c TemplateCatalog) Definitions() []TemplateSpec {
	result := make([]TemplateSpec, 0, len(c.entries))
	for _, spec := range c.entries {
		result = append(result, spec.clone())
	}
	return result
}

func (c TemplateCatalog) lookup(key string) (TemplateSpec, bool) {
	index, found := c.byKey[key]
	if !found {
		return TemplateSpec{}, false
	}
	return c.entries[index], true
}
