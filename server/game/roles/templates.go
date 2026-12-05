package roles

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/leveling"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

type TemplateSpec struct {
	Key                   string                     `json:"key"`
	Name                  string                     `json:"name"`
	Initial               json.RawMessage            `json:"initial"`
	Rarity                int                        `json:"rarity"`
	Element               string                     `json:"element"`
	Path                  string                     `json:"path"`
	WeaponAppearance      string                     `json:"weapon_appearance"`
	LevelAttributes       []combat.FighterAttributes `json:"level_attributes,omitempty"`
	LevelGrowth           combat.GrowthBonus         `json:"level_growth,omitzero"`
	Breakthroughs         [][]assets.ItemStack       `json:"breakthroughs,omitempty"`
	ProjectileActions     []uint32                   `json:"projectile_actions,omitempty"`
	UnlockCost            *assets.ItemStack          `json:"unlock_cost,omitempty"`
	RequiresAcquisition   bool                       `json:"requires_acquisition,omitempty"`
	ConstellationMaterial string                     `json:"constellation_material,omitempty"`
	Constellations        []combat.GrowthEffect      `json:"constellations,omitempty"`
	ExplorationSkill      ExplorationSkillSpec       `json:"exploration_skill"`
	SkillGrowth           []SkillGrowthSpec          `json:"skill_growth,omitempty"`
	SkillCosts            []SkillUpgradePrice        `json:"skill_costs,omitempty"`
	AffinityUnlocks       []AffinityUnlock           `json:"affinity_unlocks,omitempty"`
}

// TemplateCatalog owns the validated startup definitions and never exposes its
// backing slices or the authored save documents.
type TemplateCatalog struct {
	entries []TemplateSpec
	byKey   map[string]int
}

func (c TemplateCatalog) Len() int { return len(c.entries) }

func NewTemplateCatalog(specs []TemplateSpec) (TemplateCatalog, error) {
	if len(specs) == 0 {
		return TemplateCatalog{}, errors.New("must offer at least one template")
	}
	result := TemplateCatalog{entries: make([]TemplateSpec, 0, len(specs)), byKey: make(map[string]int, len(specs))}
	materials := make(map[string]bool, len(specs))
	starter := false
	for i, spec := range specs {
		if err := spec.PlatformTemplate().Validate(); err != nil {
			return TemplateCatalog{}, fmt.Errorf("[%d]: %w", i, err)
		}
		initial, err := Decode(spec.Initial)
		if err != nil {
			return TemplateCatalog{}, fmt.Errorf("[%d].initial: %w", i, err)
		}
		if initial.CurrentLevel() != 1 || initial.Experience != 0 || initial.Breakthrough != 0 ||
			initial.Growth.DuplicateAcquisitions != 0 || len(initial.Growth.SkillLevels) > 0 || len(initial.Growth.Equipment) != 0 {
			return TemplateCatalog{}, fmt.Errorf("[%d].initial: a newly acquired character and its skills start at level 1 with no experience or duplicates", i)
		}
		if _, found := result.byKey[spec.Key]; found {
			return TemplateCatalog{}, fmt.Errorf("[%d]: duplicate key", i)
		}
		spec = spec.clone()
		if spec.Rarity == 0 {
			spec.Rarity = 4
		}
		if spec.Element == "" {
			spec.Element = "ice"
		}
		if spec.Path == "" {
			spec.Path = "vanguard"
		}
		if spec.WeaponAppearance == "" {
			spec.WeaponAppearance = spec.Key
		}
		if spec.Breakthroughs == nil {
			spec.Breakthroughs = leveling.DefaultBreakthroughCosts("character-promotion")
		}
		if spec.LevelAttributes == nil && spec.LevelGrowth == (combat.GrowthBonus{}) {
			spec.LevelGrowth = combat.GrowthBonus{Health: 5, Damage: 1}
		}
		if !leveling.ValidRarity(spec.Rarity) || combat.ElementFromName(spec.Element) == 0 || !keys.Valid(spec.Path, 64) || !keys.Valid(spec.WeaponAppearance, 64) ||
			!spec.LevelGrowth.Valid() || !leveling.ValidBreakthroughCosts(spec.Breakthroughs) ||
			spec.LevelAttributes != nil && len(spec.LevelAttributes) != leveling.MaxLevel {
			return TemplateCatalog{}, fmt.Errorf("[%d]: invalid rarity, element, path, weapon appearance or level tables", i)
		}
		for _, attributes := range spec.LevelAttributes {
			if err := (combat.PlayerProfile{Attributes: attributes}).Validate(); err != nil {
				return TemplateCatalog{}, fmt.Errorf("[%d].level_attributes: %w", i, err)
			}
		}
		if err := spec.prepareSkills(); err != nil {
			return TemplateCatalog{}, fmt.Errorf("[%d].skill_growth: %w", i, err)
		}
		if len(spec.Constellations) > MaxConstellations || slices.ContainsFunc(spec.Constellations, func(effect combat.GrowthEffect) bool { return !effect.Valid() }) ||
			!validAffinityUnlocks(spec.AffinityUnlocks) {
			return TemplateCatalog{}, fmt.Errorf("[%d]: invalid constellation effects or affinity unlocks", i)
		}
		if spec.UnlockCost != nil && !leveling.ValidCost(*spec.UnlockCost) {
			return TemplateCatalog{}, fmt.Errorf("[%d].unlock_cost: invalid material cost", i)
		}
		if spec.ConstellationMaterial == "" {
			spec.ConstellationMaterial = "constellation." + spec.Key
		}
		if material := spec.ConstellationMaterial; material != "" {
			if !keys.Valid(material, 64) || materials[material] {
				return TemplateCatalog{}, fmt.Errorf("[%d].constellation_material: invalid or shared item key", i)
			}
			materials[material] = true
		}
		starter = starter || !spec.PlatformTemplate().RequiresAcquisition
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
	s.SkillCosts = slices.Clone(s.SkillCosts)
	for index := range s.SkillCosts {
		s.SkillCosts[index].Materials = slices.Clone(s.SkillCosts[index].Materials)
	}
	s.Breakthroughs = slices.Clone(s.Breakthroughs)
	for i := range s.Breakthroughs {
		s.Breakthroughs[i] = slices.Clone(s.Breakthroughs[i])
	}
	s.LevelAttributes = slices.Clone(s.LevelAttributes)
	for i := range s.LevelAttributes {
		s.LevelAttributes[i] = s.LevelAttributes[i].Clone()
	}
	s.Constellations = slices.Clone(s.Constellations)
	for i := range s.Constellations {
		s.Constellations[i] = combat.CloneGrowthEffect(s.Constellations[i])
	}
	s.AffinityUnlocks = slices.Clone(s.AffinityUnlocks)
	if s.UnlockCost != nil {
		cost := *s.UnlockCost
		s.UnlockCost = &cost
	}
	return s
}

func (s TemplateSpec) PlatformTemplate() characters.Template {
	return characters.Template{Key: s.Key, Name: s.Name, Initial: s.Initial, RequiresAcquisition: s.RequiresAcquisition || s.UnlockCost != nil}
}

func (c TemplateCatalog) Public() []characters.Template {
	result := make([]characters.Template, 0, len(c.entries))
	for _, spec := range c.entries {
		spec.Initial = slices.Clone(spec.Initial)
		result = append(result, spec.PlatformTemplate())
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

func (c TemplateCatalog) Lookup(key string) (TemplateSpec, bool) {
	index, found := c.byKey[key]
	if !found {
		return TemplateSpec{}, false
	}
	return c.entries[index].clone(), true
}
