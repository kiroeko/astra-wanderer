package game

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

const lightConeSlot = "light-cone"

var equipmentSlots = [...]string{lightConeSlot, "relic-1", "relic-2", "relic-3", "relic-4", "relic-5", "relic-6"}
var relicSubLevels = [...]int{15, 30, 45, 60}

type EquipmentSpec struct {
	Key           string               `json:"key"`
	Name          string               `json:"name"`
	Slot          string               `json:"slot"`
	Rarity        int                  `json:"rarity,omitempty"`
	Element       string               `json:"element,omitempty"`
	Cost          assets.ItemStack     `json:"craft_cost,omitzero"`
	Bonus         GrowthBonus          `json:"bonus,omitzero"`
	PerLevel      GrowthBonus          `json:"per_level,omitzero"`
	MaterialXP    int64                `json:"material_xp"`
	Breakthroughs [][]assets.ItemStack `json:"breakthroughs,omitempty"`
	Refinement    []RefinementPrice    `json:"refinement,omitempty"`
	Relic         *RelicSpec           `json:"relic,omitempty"`
}

type RefinementPrice struct {
	Gold    int64        `json:"gold"`
	Bonus   GrowthBonus  `json:"bonus,omitzero"`
	Passive GrowthEffect `json:"passive,omitzero"`
}

type RelicSpec struct {
	Set   string       `json:"set"`
	Main  []RelicAffix `json:"main"`
	Minor []RelicAffix `json:"sub"`
}

type RelicAffix struct {
	Key      string      `json:"key"`
	Weight   uint32      `json:"weight"`
	Bonus    GrowthBonus `json:"bonus"`
	PerLevel GrowthBonus `json:"per_level,omitzero"`
}

type RelicSetSpec struct {
	Key  string       `json:"key"`
	Two  GrowthEffect `json:"two"`
	Four GrowthEffect `json:"four"`
}

type GrowthEffect struct {
	Attributes   GrowthBonus      `json:"attributes,omitzero"`
	ActionDamage map[uint32]int32 `json:"action_damage,omitempty"`
}

func cloneGrowthEffect(effect GrowthEffect) GrowthEffect {
	effect.ActionDamage = maps.Clone(effect.ActionDamage)
	return effect
}

func (effect GrowthEffect) valid() bool {
	if !effect.Attributes.valid() || len(effect.ActionDamage) > combat.MaxProjectileActions {
		return false
	}
	for action, bonus := range effect.ActionDamage {
		if action != combat.MeleeAction && action < combat.MinProjectileAction || bonus < 1 || bonus > 1_000_000 {
			return false
		}
	}
	return true
}

func (item EquipmentSpec) category() assets.Category {
	if item.Slot == lightConeSlot {
		return assets.LightCone
	}
	return assets.Relic
}

func (item EquipmentSpec) assetDefinition() assets.ItemDefinition {
	result := assets.ItemDefinition{Category: item.category(), Rarity: item.Rarity}
	if item.Relic != nil {
		result.EquipmentData, _ = json.Marshal(equipmentGrowth{Relic: item.Relic})
	}
	return result
}

func (item EquipmentSpec) valid() bool {
	if !keys.Valid(item.Key, 64) || !keys.ValidDisplayName(item.Name) || !slices.Contains(equipmentSlots[:], item.Slot) ||
		item.MaterialXP < 1 || item.MaterialXP > 1_000_000 || item.Cost != (assets.ItemStack{}) && !validGrowthCost(item.Cost) ||
		!item.Bonus.valid() || !item.PerLevel.valid() {
		return false
	}
	if item.category() == assets.Relic {
		return item.Relic != nil && item.Rarity >= 0 && item.Rarity <= 5 && item.Element == "" &&
			len(item.Breakthroughs) == 0 && len(item.Refinement) == 0 && item.Relic.valid()
	}
	if item.Relic != nil || !validGrowthElement(item.Element) || !validGrowthRarity(item.Rarity) ||
		!validBreakthroughCosts(item.Breakthroughs) || len(item.Refinement) != maxRefinement {
		return false
	}
	for _, step := range item.Refinement {
		if step.Gold < 1 || step.Gold > 1_000_000 || !step.Bonus.valid() || !step.Passive.valid() {
			return false
		}
	}
	return true
}

func validGrowthElement(element string) bool {
	switch element {
	case "ice", "fire", "wind", "lightning":
		return true
	default:
		return false
	}
}

func validGrowthRarity(rarity int) bool { return rarity == 4 || rarity == 5 }

func validBreakthroughCosts(costs [][]assets.ItemStack) bool {
	if len(costs) != growthStages {
		return false
	}
	for _, cost := range costs {
		if _, err := normalizedCosts(cost); err != nil || len(cost) == 0 {
			return false
		}
	}
	return true
}

func (relic RelicSpec) valid() bool {
	return keys.Valid(relic.Set, 64) && validRelicPool(relic.Main, 2, true) && validRelicPool(relic.Minor, 1, false)
}

func validRelicPool(pool []RelicAffix, required int, main bool) bool {
	if len(pool) < required || len(pool) > 32 {
		return false
	}
	seen := make(map[string]bool, len(pool))
	for _, affix := range pool {
		if !keys.Valid(affix.Key, 64) || seen[affix.Key] || affix.Weight == 0 || affix.Weight > 1_000_000 ||
			!affix.Bonus.valid() || !affix.PerLevel.valid() || !main && affix.PerLevel != (GrowthBonus{}) {
			return false
		}
		seen[affix.Key] = true
	}
	return true
}

// The asset service copies the authored roll table when the instance enters
// a backpack. Its random ID selects the same rolls across claims and restores.
type equipmentGrowth struct {
	Experience         int64      `json:"experience,omitempty"`
	InvestedExperience int64      `json:"invested_experience,omitempty"`
	Breakthrough       int        `json:"breakthrough,omitempty"`
	Refinement         int        `json:"refinement,omitempty"`
	Relic              *RelicSpec `json:"relic,omitempty"`
}

func (g equipmentGrowth) materialExperience(spec EquipmentSpec) int64 {
	return spec.MaterialXP + g.InvestedExperience*85/100
}

func (g equipmentGrowth) levels(item assets.Equipment) levelGrowth {
	return levelGrowth{Level: item.Level, Experience: g.Experience, Breakthrough: g.Breakthrough}
}

func (g equipmentGrowth) limit(category assets.Category) int {
	if category == assets.Relic {
		return maxGrowthLevel
	}
	return (g.Breakthrough + 1) * growthLevelStep
}

func gearProgress(item assets.Equipment, spec EquipmentSpec) (equipmentGrowth, error) {
	var progress equipmentGrowth
	if err := json.Unmarshal(item.Data, &progress); err != nil {
		return equipmentGrowth{}, err
	}
	if item.Category != spec.category() || !progress.levels(item).valid(progress.limit(item.Category)) ||
		item.Level < progress.Breakthrough*growthLevelStep ||
		progress.InvestedExperience < progress.Experience || progress.InvestedExperience > maxGrowthXP ||
		progress.Refinement < 0 || progress.Refinement > maxRefinement ||
		item.Category == assets.LightCone && progress.Relic != nil ||
		item.Category == assets.Relic && (progress.Relic == nil || !progress.Relic.valid() || progress.Relic.Set != spec.Relic.Set ||
			progress.Breakthrough != 0 || progress.Refinement != 0) {
		return equipmentGrowth{}, fmt.Errorf("invalid growth state for equipment %q", item.ID)
	}
	return progress, nil
}

func drawAffix(pool []RelicAffix, id string, draw byte, exclude string) RelicAffix {
	var weight uint64
	for _, affix := range pool {
		if affix.Key != exclude {
			weight += uint64(affix.Weight)
		}
	}
	digest := sha256.Sum256(append([]byte(id), draw))
	random := binary.LittleEndian.Uint64(digest[:]) % weight
	for _, affix := range pool {
		if affix.Key == exclude {
			continue
		}
		if random < uint64(affix.Weight) {
			return affix
		}
		random -= uint64(affix.Weight)
	}
	panic("unreachable weighted affix draw")
}

type equippedAffix struct {
	Key   string      `json:"key"`
	Bonus GrowthBonus `json:"bonus"`
}

func relicAffixes(relic RelicSpec, id string, level int) (main, minor []equippedAffix) {
	first := drawAffix(relic.Main, id, 0, "")
	second := drawAffix(relic.Main, id, 1, first.Key)
	for _, affix := range []RelicAffix{first, second} {
		main = append(main, equippedAffix{Key: affix.Key, Bonus: affix.Bonus.plus(affix.PerLevel, level-1)})
	}
	for i, threshold := range relicSubLevels {
		if level < threshold {
			break
		}
		affix := drawAffix(relic.Minor, id, byte(i+2), "")
		minor = append(minor, equippedAffix{Key: affix.Key, Bonus: affix.Bonus})
	}
	return main, minor
}
