package combat

import "maps"

type GrowthBonus struct {
	Health int32 `json:"max_health,omitempty"`
	Damage int32 `json:"attack_damage,omitempty"`
	Range  int32 `json:"attack_range,omitempty"`
	Speed  int32 `json:"move_units_per_tick,omitempty"`
	Ranged int32 `json:"ranged_damage,omitempty"`
}

func (b GrowthBonus) Valid() bool {
	return min(b.Health, b.Damage, b.Range, b.Speed, b.Ranged) >= 0 && max(b.Health, b.Damage, b.Range, b.Speed, b.Ranged) <= 1_000_000
}

func (b GrowthBonus) Plus(other GrowthBonus, multiplier int) GrowthBonus {
	add := func(value, increment int32) int32 {
		return int32(min(1_000_000, int64(value)+int64(increment)*int64(multiplier)))
	}
	return GrowthBonus{
		Health: add(b.Health, other.Health), Damage: add(b.Damage, other.Damage),
		Range: add(b.Range, other.Range), Speed: add(b.Speed, other.Speed), Ranged: add(b.Ranged, other.Ranged),
	}
}

type GrowthEffect struct {
	Attributes   GrowthBonus      `json:"attributes,omitzero"`
	ActionDamage map[uint32]int32 `json:"action_damage,omitempty"`
}

func CloneGrowthEffect(effect GrowthEffect) GrowthEffect {
	effect.ActionDamage = maps.Clone(effect.ActionDamage)
	return effect
}

func (effect GrowthEffect) Valid() bool {
	if !effect.Attributes.Valid() || len(effect.ActionDamage) > MaxProjectileActions {
		return false
	}
	for action, bonus := range effect.ActionDamage {
		if action != MeleeAction && action < MinProjectileAction || bonus < 1 || bonus > 1_000_000 {
			return false
		}
	}
	return true
}
