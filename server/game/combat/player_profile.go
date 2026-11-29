// Package combat describes the game data consumed by the native combat worlds.
package combat

import "errors"

// PlayerProfile carries the attributes understood by the current native
// combat worlds. An absent value uses the world's authored default.
type PlayerProfile struct {
	Spawn      *SpawnPosition    `json:"spawn,omitempty"`
	Attributes FighterAttributes `json:"attributes,omitzero"`
	Passage    *PassageCombat    `json:"passage,omitempty"`
	// ChargedBow comes from the admitted character's authored template.
	ChargedBow        bool  `json:"charged_bow,omitempty"`
	RangedDamageBonus int32 `json:"ranged_damage_bonus,omitempty"`
}

// PassageCombat is generated solely by the expedition authority at a source
// departure. It is transient admission data, not a character save or client
// request field. Cooldown durations use the source clock until arrival.
type PassageCombat struct {
	Health         int32  `json:"health"`
	TickRate       uint32 `json:"tick_rate"`
	MeleeWait      uint32 `json:"melee_wait,omitempty"`
	BowWait        uint32 `json:"bow_wait,omitempty"`
	ChargedBowWait uint32 `json:"charged_bow_wait,omitempty"`
}

func (p PassageCombat) Validate() error {
	if p.Health < 1 || p.Health > 1_000_000 || p.TickRate < 1 || p.TickRate > 240 {
		return errors.New("invalid transferred combat state")
	}
	return nil
}

type SpawnPosition struct {
	X int32 `json:"x"`
	Z int32 `json:"z"`
}

type FighterAttributes struct {
	MaxHealth *int32 `json:"max_health,omitempty"`
	MoveSpeed *int32 `json:"move_units_per_tick,omitempty"`
	Damage    *int32 `json:"attack_damage,omitempty"`
	Range     *int32 `json:"attack_range,omitempty"`
}

func (p PlayerProfile) Validate() error {
	if p.RangedDamageBonus < 0 || p.RangedDamageBonus > 1_000_000 {
		return errors.New("ranged damage bonus is outside the supported range")
	}
	if p.Passage != nil {
		if err := p.Passage.Validate(); err != nil {
			return err
		}
	}
	values := []struct {
		value   *int32
		minimum int32
		maximum int32
	}{
		{p.Attributes.MaxHealth, 1, 1_000_000},
		{p.Attributes.MoveSpeed, 0, 2_000},
		{p.Attributes.Damage, 0, 1_000_000},
		{p.Attributes.Range, 0, 1_000_000},
	}
	for _, item := range values {
		if item.value != nil && (*item.value < item.minimum || *item.value > item.maximum) {
			return errors.New("fighter attribute is outside the supported range")
		}
	}
	return nil
}
