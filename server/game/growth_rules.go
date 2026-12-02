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
	Key     string               `json:"key"`
	Name    string               `json:"name"`
	Slot    string               `json:"slot"`
	Cost    assets.ItemStack     `json:"cost"`
	Bonus   GrowthBonus          `json:"bonus"`
	Upgrade EquipmentUpgradeSpec `json:"upgrade,omitzero"`
}

type EquipmentUpgradeSpec struct {
	MaxLevel int              `json:"max_level"`
	Cost     assets.ItemStack `json:"cost"`
	PerLevel GrowthBonus      `json:"per_level"`
}

type GrowthRules struct {
	PerLevel             GrowthBonus              `json:"per_level"`
	PerRefinement        GrowthBonus              `json:"per_refinement"`
	Equipment            []EquipmentSpec          `json:"equipment"`
	ExperienceMaterials  []ExperienceMaterialSpec `json:"experience_materials,omitempty"`
	DuplicateOverflow    DuplicateOverflowSpec    `json:"duplicate_overflow"`
	FavorSecondsPerPoint int64                    `json:"favor_seconds_per_point"`
}

type ExperienceMaterialSpec struct {
	Key        string `json:"key"`
	Experience int64  `json:"experience"`
}

type DuplicateOverflowSpec struct {
	DrawItem string `json:"draw_item"`
	Currency string `json:"currency"`
	Points   int64  `json:"points"`
}

func DefaultGrowthRules() GrowthRules {
	return GrowthRules{PerLevel: GrowthBonus{Health: 5, Damage: 1}, PerRefinement: GrowthBonus{Health: 10, Damage: 2},
		FavorSecondsPerPoint: 60,
		DuplicateOverflow:    DuplicateOverflowSpec{DrawItem: "character-draw", Currency: "character-exchange", Points: 1},
		ExperienceMaterials:  []ExperienceMaterialSpec{{Key: "forest-supply", Experience: 25}, {Key: "ruins-token", Experience: 40}},
		Equipment: []EquipmentSpec{
			{Key: "trail-emblem", Name: "巡林徽章", Slot: "badge", Cost: assets.ItemStack{Key: "forest-supply", Quantity: 1}, Bonus: GrowthBonus{Damage: 5},
				Upgrade: EquipmentUpgradeSpec{MaxLevel: 20, Cost: assets.ItemStack{Key: "forest-supply", Quantity: 2}, PerLevel: GrowthBonus{Damage: 1}}},
			{Key: "ruin-charm", Name: "遗迹护符", Slot: "accessory", Cost: assets.ItemStack{Key: "ruins-token", Quantity: 1}, Bonus: GrowthBonus{Health: 25},
				Upgrade: EquipmentUpgradeSpec{MaxLevel: 20, Cost: assets.ItemStack{Key: "ruins-token", Quantity: 1}, PerLevel: GrowthBonus{Health: 3}}},
		}}
}

func (g GrowthRules) Validate() error {
	if !g.PerLevel.valid() || !g.PerRefinement.valid() {
		return fmt.Errorf("growth coefficients must be between 0 and 1,000,000")
	}
	if g.FavorSecondsPerPoint < 1 {
		return errors.New("favor_seconds_per_point must be positive")
	}
	if overflow := g.DuplicateOverflow; !keys.Valid(overflow.DrawItem, 64) || !assets.ValidCurrency(overflow.Currency) ||
		overflow.Points < 1 || overflow.Points > assets.MaxWalletBalance {
		return errors.New("duplicate_overflow requires a draw item, currency, and positive points")
	}
	seen := make(map[string]bool, len(g.Equipment))
	for _, item := range g.Equipment {
		if !keys.Valid(item.Key, 64) || !keys.Valid(item.Slot, 32) || item.Slot == "weapon" || item.Name == "" || len([]rune(item.Name)) > 64 ||
			seen[item.Key] || !validGrowthCost(item.Cost) || !item.Bonus.valid() {
			return fmt.Errorf("invalid or duplicate growth equipment %q", item.Key)
		}
		if upgrade := item.Upgrade; upgrade != (EquipmentUpgradeSpec{}) && (upgrade.MaxLevel < 2 || upgrade.MaxLevel > 10_000 ||
			!validGrowthCost(upgrade.Cost) || !upgrade.PerLevel.valid()) {
			return fmt.Errorf("invalid growth equipment upgrade %q", item.Key)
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
	Item  string `json:"item"`
	Level int    `json:"level"`
}

const defaultEquipmentPreset = "default"

type equipmentPreset struct {
	Name  string            `json:"name"`
	Slots map[string]string `json:"slots,omitempty"` // Slot to owned equipment instance ID.
}

type characterGrowth struct {
	Refinement            int                          `json:"refinement,omitempty"`
	DuplicateAcquisitions int64                        `json:"duplicate_acquisitions,omitempty"`
	Owned                 map[string]equipmentInstance `json:"-"` // Read from the account backpack when evaluating equipment.
	Presets               map[string]equipmentPreset   `json:"equipment_presets,omitempty"`
	SkillLevels           map[string]int               `json:"skill_levels,omitempty"`
}

func (g characterGrowth) copiesReceived() int64 { return 1 + g.DuplicateAcquisitions }

func (g characterGrowth) equipmentPreset(key string) (equipmentPreset, bool) {
	if key == "" || key == defaultEquipmentPreset {
		if preset, found := g.Presets[defaultEquipmentPreset]; found {
			return preset, true
		}
		return equipmentPreset{Name: "默认"}, true
	}
	preset, found := g.Presets[key]
	return preset, found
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

func (g GrowthRules) profile(saved growthSave, preset equipmentPreset) combat.PlayerProfile {
	level := int64(saved.level() - 1)
	refinement := int64(saved.Growth.Refinement)
	health := level*int64(g.PerLevel.Health) + refinement*int64(g.PerRefinement.Health)
	damage := level*int64(g.PerLevel.Damage) + refinement*int64(g.PerRefinement.Damage)
	for slot, instance := range preset.Slots {
		owned := saved.Growth.Owned[instance]
		if spec, found := g.equipment(owned.Item); found && spec.Slot == slot {
			levels := int64(min(owned.Level, max(1, spec.Upgrade.MaxLevel)) - 1)
			health += int64(spec.Bonus.Health) + levels*int64(spec.Upgrade.PerLevel.Health)
			damage += int64(spec.Bonus.Damage) + levels*int64(spec.Upgrade.PerLevel.Damage)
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
	growth := saved.Growth
	if growth.DuplicateAcquisitions < 0 || growth.DuplicateAcquisitions >= math.MaxInt64 || growth.Refinement < 0 ||
		growth.Refinement > maxRefinement || int64(growth.Refinement) > growth.DuplicateAcquisitions {
		return growthSave{}, errors.New("invalid character duplicate acquisitions or refinement")
	}
	if err := growth.validateEquipment(); err != nil {
		return growthSave{}, err
	}
	for key, level := range growth.SkillLevels {
		if !keys.Valid(key, 64) || level < 2 || level > 10_000 {
			return growthSave{}, errors.New("invalid saved skill level")
		}
	}
	if err := (combat.PlayerProfile{Attributes: saved.Attributes}).Validate(); err != nil {
		return growthSave{}, err
	}
	return saved, nil
}
