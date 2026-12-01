package game

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

type TemplateSpec struct {
	Key                 string            `json:"key"`
	Name                string            `json:"name"`
	Initial             json.RawMessage   `json:"initial"`
	ProjectileActions   []uint32          `json:"projectile_actions,omitempty"`
	UnlockCost          *assets.ItemStack `json:"unlock_cost,omitempty"`
	RequiresAcquisition bool              `json:"requires_acquisition,omitempty"`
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
	starter := false
	for i, spec := range specs {
		if err := spec.public().Validate(); err != nil {
			return TemplateCatalog{}, fmt.Errorf("[%d]: %w", i, err)
		}
		initial, err := parseCharacterSave(spec.Initial)
		if err != nil {
			return TemplateCatalog{}, fmt.Errorf("[%d].initial: %w", i, err)
		}
		if initial.level() != 1 || initial.Experience != 0 {
			return TemplateCatalog{}, fmt.Errorf("[%d].initial: a newly acquired character starts at level 1 with no experience", i)
		}
		if _, found := result.byKey[spec.Key]; found {
			return TemplateCatalog{}, fmt.Errorf("[%d]: duplicate key", i)
		}
		spec = spec.clone()
		slices.Sort(spec.ProjectileActions)
		if err := combat.ValidateProjectileActions(spec.ProjectileActions); err != nil {
			return TemplateCatalog{}, fmt.Errorf("[%d].projectile_actions: %w", i, err)
		}
		if spec.UnlockCost != nil && !validGrowthCost(*spec.UnlockCost) {
			return TemplateCatalog{}, fmt.Errorf("[%d].unlock_cost: invalid material cost", i)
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

func (s TemplateSpec) clone() TemplateSpec {
	s.Initial = slices.Clone(s.Initial)
	s.ProjectileActions = slices.Clone(s.ProjectileActions)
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
