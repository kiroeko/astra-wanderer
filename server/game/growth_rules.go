package game

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

const maxRefinement = 6

type GrowthBonus struct {
	Health int32 `json:"max_health"`
	Damage int32 `json:"attack_damage"`
}

type EquipmentSpec struct {
	Key   string            `json:"key"`
	Name  string            `json:"name"`
	Slot  string            `json:"slot"`
	Cost  backend.ItemStack `json:"cost"`
	Bonus GrowthBonus       `json:"bonus"`
}

type AcquisitionSpec struct {
	Template backend.CharacterTemplate
	Cost     backend.ItemStack
}

type GrowthRules struct {
	PerLevel      GrowthBonus       `json:"per_level"`
	PerRefinement GrowthBonus       `json:"per_refinement"`
	Equipment     []EquipmentSpec   `json:"equipment"`
	Acquisitions  []AcquisitionSpec `json:"-"`
}

func DefaultGrowthRules() GrowthRules {
	return GrowthRules{PerLevel: GrowthBonus{Health: 5, Damage: 1}, PerRefinement: GrowthBonus{Health: 10, Damage: 2},
		Equipment: []EquipmentSpec{
			{Key: "trail-blade", Name: "巡林剑", Slot: "weapon", Cost: backend.ItemStack{Key: "forest-supply", Quantity: 1}, Bonus: GrowthBonus{Damage: 5}},
			{Key: "ruin-charm", Name: "遗迹护符", Slot: "accessory", Cost: backend.ItemStack{Key: "ruins-token", Quantity: 1}, Bonus: GrowthBonus{Health: 25}},
		}}
}

func (g GrowthRules) Validate() error {
	if !g.PerLevel.valid() || !g.PerRefinement.valid() {
		return fmt.Errorf("growth coefficients must be between 0 and 1,000,000")
	}
	seen := make(map[string]bool, len(g.Equipment))
	for _, item := range g.Equipment {
		if !backend.ValidKey(item.Key, 64) || !backend.ValidKey(item.Slot, 32) || item.Name == "" || len([]rune(item.Name)) > 64 ||
			seen[item.Key] || !validGrowthCost(item.Cost) || !item.Bonus.valid() {
			return fmt.Errorf("invalid or duplicate growth equipment %q", item.Key)
		}
		seen[item.Key] = true
	}
	for _, option := range g.Acquisitions {
		if !validGrowthCost(option.Cost) {
			return fmt.Errorf("invalid growth acquisition cost for template %q", option.Template.Key)
		}
	}
	return nil
}

func validGrowthCost(cost backend.ItemStack) bool {
	return backend.ValidKey(cost.Key, 64) && cost.Quantity >= 1 && cost.Quantity <= 1_000_000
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
	Attributes combat.FighterAttributes        `json:"attributes"`
	Positions  map[string]combat.SpawnPosition `json:"positions"`
	Experience int64                           `json:"experience"`
	Growth     characterGrowth                 `json:"growth"`
}

func (g GrowthRules) profile(character backend.Character, saved growthSave) combat.PlayerProfile {
	level := int64(CharacterLevel(character) - 1)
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
	attributes := saved.Attributes
	// Keep absent values on the native defaults until growth changes them. A
	// deliberately zero base attack is still a valid authored attribute.
	if health != 0 {
		value := int32(min(1_000_000, int64(withDefault(attributes.MaxHealth, 200))+health))
		attributes.MaxHealth = &value
	}
	if damage != 0 {
		value := int32(min(1_000_000, int64(withDefault(attributes.Damage, 10))+damage))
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

func readGrowthSave(character backend.Character) (growthSave, error) {
	var saved growthSave
	err := json.Unmarshal(character.Save.Data, &saved)
	return saved, err
}

func withDefault(value *int32, fallback int32) int32 {
	if value != nil {
		return *value
	}
	return fallback
}
