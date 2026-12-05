package equipment

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/leveling"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

const LightConeSlot = "light-cone"
const MaxRefinement = 6

var equipmentSlots = [...]string{LightConeSlot, "relic-1", "relic-2", "relic-3", "relic-4", "relic-5", "relic-6"}

func SlotKeys() [7]string     { return equipmentSlots }
func IsSlot(slot string) bool { return slices.Contains(equipmentSlots[:], slot) }

var relicSubLevels = [...]int{15, 30, 45, 60}

type Spec struct {
	Key           string               `json:"key"`
	Name          string               `json:"name"`
	Slot          string               `json:"slot"`
	Rarity        int                  `json:"rarity,omitempty"`
	Path          string               `json:"path,omitempty"`
	Cost          assets.ItemStack     `json:"craft_cost,omitzero"`
	Bonus         combat.GrowthBonus   `json:"bonus,omitzero"`
	PerLevel      combat.GrowthBonus   `json:"per_level,omitzero"`
	MaterialXP    int64                `json:"material_xp"`
	Breakthroughs [][]assets.ItemStack `json:"breakthroughs,omitempty"`
	Refinement    []RefinementPrice    `json:"refinement,omitempty"`
	Relic         *RelicSpec           `json:"relic,omitempty"`
}

type RefinementPrice struct {
	Gold    int64               `json:"gold"`
	Bonus   combat.GrowthBonus  `json:"bonus,omitzero"`
	Passive combat.GrowthEffect `json:"passive,omitzero"`
}

type RelicSpec struct {
	Set   string  `json:"set"`
	Main  []Affix `json:"main"`
	Minor []Affix `json:"sub"`
}

type Affix struct {
	Key      string             `json:"key"`
	Weight   uint32             `json:"weight"`
	Bonus    combat.GrowthBonus `json:"bonus"`
	PerLevel combat.GrowthBonus `json:"per_level,omitzero"`
}

type RelicSet struct {
	Key  string              `json:"key"`
	Two  combat.GrowthEffect `json:"two"`
	Four combat.GrowthEffect `json:"four"`
}

func (item Spec) Category() assets.Category {
	if item.Slot == LightConeSlot {
		return assets.LightCone
	}
	return assets.Relic
}

func (item Spec) Fits(path string) bool {
	return item.Slot != LightConeSlot || item.Path == path
}

func (item Spec) AssetDefinition() assets.ItemDefinition {
	result := assets.ItemDefinition{Category: item.Category(), Rarity: item.Rarity}
	if item.Relic != nil {
		result.EquipmentData, _ = json.Marshal(State{Relic: item.Relic})
	}
	return result
}

func (item Spec) Valid() bool {
	if !keys.Valid(item.Key, 64) || !keys.ValidDisplayName(item.Name) || !slices.Contains(equipmentSlots[:], item.Slot) ||
		item.MaterialXP < 1 || item.MaterialXP > 1_000_000 || item.Cost != (assets.ItemStack{}) && !leveling.ValidCost(item.Cost) ||
		!item.Bonus.Valid() || !item.PerLevel.Valid() {
		return false
	}
	if item.Category() == assets.Relic {
		return item.Relic != nil && item.Rarity >= 0 && item.Rarity <= 5 && item.Path == "" &&
			len(item.Breakthroughs) == 0 && len(item.Refinement) == 0 && item.Relic.valid()
	}
	if item.Relic != nil || !keys.Valid(item.Path, 64) || !leveling.ValidRarity(item.Rarity) ||
		!leveling.ValidBreakthroughCosts(item.Breakthroughs) || len(item.Refinement) != MaxRefinement {
		return false
	}
	for _, step := range item.Refinement {
		if step.Gold < 1 || step.Gold > 1_000_000 || !step.Bonus.Valid() || !step.Passive.Valid() {
			return false
		}
	}
	return true
}

func (relic RelicSpec) valid() bool {
	return keys.Valid(relic.Set, 64) && validRelicPool(relic.Main, 2, true) && validRelicPool(relic.Minor, 1, false)
}

func validRelicPool(pool []Affix, required int, main bool) bool {
	if len(pool) < required || len(pool) > 32 {
		return false
	}
	seen := make(map[string]bool, len(pool))
	for _, affix := range pool {
		if !keys.Valid(affix.Key, 64) || seen[affix.Key] || affix.Weight == 0 || affix.Weight > 1_000_000 ||
			!affix.Bonus.Valid() || !affix.PerLevel.Valid() || !main && affix.PerLevel != (combat.GrowthBonus{}) {
			return false
		}
		seen[affix.Key] = true
	}
	return true
}

// The asset service copies the authored roll table when the instance enters
// a backpack. Its random ID selects the same rolls across claims and restores.
type State struct {
	Experience         int64      `json:"experience,omitempty"`
	InvestedExperience int64      `json:"invested_experience,omitempty"`
	Breakthrough       int        `json:"breakthrough,omitempty"`
	Refinement         int        `json:"refinement,omitempty"`
	Relic              *RelicSpec `json:"relic,omitempty"`
}

func (g State) MaterialExperience(spec Spec) int64 {
	return spec.MaterialXP + g.InvestedExperience*85/100
}

func (g State) Levels(item assets.Equipment) leveling.Progress {
	return leveling.Progress{Level: item.Level, Experience: g.Experience, Breakthrough: g.Breakthrough}
}

func (g State) Limit(category assets.Category) int {
	if category == assets.Relic {
		return leveling.MaxLevel
	}
	return (g.Breakthrough + 1) * leveling.LevelStep
}

func Decode(item assets.Equipment, spec Spec) (State, error) {
	var progress State
	if err := json.Unmarshal(item.Data, &progress); err != nil {
		return State{}, err
	}
	if item.Category != spec.Category() || !progress.Levels(item).Valid(progress.Limit(item.Category)) ||
		item.Level < progress.Breakthrough*leveling.LevelStep ||
		progress.InvestedExperience < progress.Experience || progress.InvestedExperience > leveling.MaxExperience ||
		progress.Refinement < 0 || progress.Refinement > MaxRefinement ||
		item.Category == assets.LightCone && progress.Relic != nil ||
		item.Category == assets.Relic && (progress.Relic == nil || !progress.Relic.valid() || progress.Relic.Set != spec.Relic.Set ||
			progress.Breakthrough != 0 || progress.Refinement != 0) {
		return State{}, fmt.Errorf("invalid growth state for equipment %q", item.ID)
	}
	return progress, nil
}

func drawAffix(pool []Affix, id string, draw byte, exclude string) Affix {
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

type RolledAffix struct {
	Key   string             `json:"key"`
	Bonus combat.GrowthBonus `json:"bonus"`
}

func RollAffixes(relic RelicSpec, id string, level int) (main, minor []RolledAffix) {
	first := drawAffix(relic.Main, id, 0, "")
	second := drawAffix(relic.Main, id, 1, first.Key)
	for _, affix := range []Affix{first, second} {
		main = append(main, RolledAffix{Key: affix.Key, Bonus: affix.Bonus.Plus(affix.PerLevel, level-1)})
	}
	for i, threshold := range relicSubLevels {
		if level < threshold {
			break
		}
		affix := drawAffix(relic.Minor, id, byte(i+2), "")
		minor = append(minor, RolledAffix{Key: affix.Key, Bonus: affix.Bonus})
	}
	return main, minor
}
