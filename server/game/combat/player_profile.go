// Package combat describes the game data consumed by the native combat worlds.
package combat

import "errors"

// PlayerProfile carries the attributes understood by the current native
// combat worlds. An absent value uses the world's authored default.
type PlayerProfile struct {
	Spawn      *SpawnPosition    `json:"spawn,omitempty"`
	Attributes FighterAttributes `json:"attributes,omitzero"`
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
