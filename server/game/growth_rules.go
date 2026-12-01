package game

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

const (
	maxRefinement = 6
	xpPerLevel    = 100
	xpLimit       = 1_000_000_000_000
)

type GrowthBonus struct {
	Health int32 `json:"max_health"`
	Damage int32 `json:"attack_damage"`
}

type EquipmentSpec struct {
	Key   string           `json:"key"`
	Name  string           `json:"name"`
	Slot  string           `json:"slot"`
	Cost  assets.ItemStack `json:"cost"`
	Bonus GrowthBonus      `json:"bonus"`
}

type GrowthRules struct {
	PerLevel            GrowthBonus              `json:"per_level"`
	PerRefinement       GrowthBonus              `json:"per_refinement"`
	Equipment           []EquipmentSpec          `json:"equipment"`
	ExperienceMaterials []ExperienceMaterialSpec `json:"experience_materials,omitempty"`
}

type ExperienceMaterialSpec struct {
	Key        string `json:"key"`
	Experience int64  `json:"experience"`
}

func DefaultGrowthRules() GrowthRules {
	return GrowthRules{PerLevel: GrowthBonus{Health: 5, Damage: 1}, PerRefinement: GrowthBonus{Health: 10, Damage: 2},
		ExperienceMaterials: []ExperienceMaterialSpec{{Key: "forest-supply", Experience: 25}, {Key: "ruins-token", Experience: 40}},
		Equipment: []EquipmentSpec{
			{Key: "trail-blade", Name: "巡林剑", Slot: "weapon", Cost: assets.ItemStack{Key: "forest-supply", Quantity: 1}, Bonus: GrowthBonus{Damage: 5}},
			{Key: "ruin-charm", Name: "遗迹护符", Slot: "accessory", Cost: assets.ItemStack{Key: "ruins-token", Quantity: 1}, Bonus: GrowthBonus{Health: 25}},
		}}
}

func (g GrowthRules) Validate() error {
	if !g.PerLevel.valid() || !g.PerRefinement.valid() {
		return fmt.Errorf("growth coefficients must be between 0 and 1,000,000")
	}
	seen := make(map[string]bool, len(g.Equipment))
	for _, item := range g.Equipment {
		if !keys.Valid(item.Key, 64) || !keys.Valid(item.Slot, 32) || item.Name == "" || len([]rune(item.Name)) > 64 ||
			seen[item.Key] || !validGrowthCost(item.Cost) || !item.Bonus.valid() {
			return fmt.Errorf("invalid or duplicate growth equipment %q", item.Key)
		}
		seen[item.Key] = true
	}
	clear(seen)
	for _, material := range g.ExperienceMaterials {
		if !keys.Valid(material.Key, 64) || seen[material.Key] || material.Experience < 1 || material.Experience > 1_000_000 {
			return fmt.Errorf("invalid or duplicate character experience material %q", material.Key)
		}
		seen[material.Key] = true
	}
	return nil
}

func validGrowthCost(cost assets.ItemStack) bool {
	return keys.Valid(cost.Key, 64) && cost.Quantity >= 1 && cost.Quantity <= 1_000_000
}

func (b GrowthBonus) valid() bool {
	return b.Health >= 0 && b.Health <= 1_000_000 && b.Damage >= 0 && b.Damage <= 1_000_000
}

type equipmentInstance struct {
	ID   string `json:"id"`
	Item string `json:"item"`
}

type characterGrowth struct {
	Refinement int                          `json:"refinement,omitempty"`
	Owned      map[string]equipmentInstance `json:"owned,omitempty"`    // Equipment template key to owned instance.
	Equipped   map[string]string            `json:"equipped,omitempty"` // Slot to equipment template key.
}

type growthSave struct {
	Level      *int                               `json:"level"`
	Attributes combat.FighterAttributes           `json:"attributes"`
	Positions  map[string]netcode.SpatialPosition `json:"positions"`
	Experience int64                              `json:"experience"`
	Growth     characterGrowth                    `json:"growth"`
}

func (s growthSave) level() int {
	if s.Level != nil {
		return *s.Level
	}
	return 1
}

func (g GrowthRules) profile(saved growthSave) combat.PlayerProfile {
	level := int64(saved.level() - 1)
	refinement := int64(min(max(0, saved.Growth.Refinement), maxRefinement))
	health := level*int64(g.PerLevel.Health) + refinement*int64(g.PerRefinement.Health)
	damage := level*int64(g.PerLevel.Damage) + refinement*int64(g.PerRefinement.Damage)
	for slot, item := range saved.Growth.Equipped {
		if owned := saved.Growth.Owned[item]; owned.ID == "" || owned.Item != item {
			continue
		}
		if spec, found := g.equipment(item); found && spec.Slot == slot {
			health += int64(spec.Bonus.Health)
			damage += int64(spec.Bonus.Damage)
		}
	}
	attributes := saved.Attributes.Effective()
	if health != 0 {
		value := int32(min(1_000_000, int64(*attributes.MaxHealth)+health))
		attributes.MaxHealth = &value
	}
	if damage != 0 {
		value := int32(min(1_000_000, int64(*attributes.Damage)+damage))
		attributes.Damage = &value
	}
	return combat.PlayerProfile{Attributes: attributes, RangedDamageBonus: int32(min(1_000_000, damage))}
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
	if saved.level() < 1 || saved.level() > 10_000 || saved.Experience < 0 || saved.Experience > xpLimit {
		return growthSave{}, errors.New("invalid character level or experience")
	}
	if err := (combat.PlayerProfile{Attributes: saved.Attributes}).Validate(); err != nil {
		return growthSave{}, err
	}
	return saved, nil
}
