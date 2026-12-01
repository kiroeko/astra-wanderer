package combat

import "errors"

const (
	AllyRevivalAction    = 6
	MaxRevivalDelayMS    = 10_000
	MaxRevivalCooldownMS = 600_000
)

type RevivalEffect struct {
	DelayMS       uint32 `json:"delay_ms"`
	HealthPercent int32  `json:"health_percent"`
}

type AllyRevival struct {
	RevivalEffect
	Range      int32  `json:"range"`
	CooldownMS uint32 `json:"cooldown_ms"`
}

// RevivalSkills are authored with the character template. OnDefeat triggers
// once per character per room attempt. An ally cast survives the caster's defeat.
type RevivalSkills struct {
	OnDefeat RevivalEffect `json:"on_defeat,omitzero"`
	Ally     AllyRevival   `json:"ally,omitzero"`
}

func (r RevivalEffect) valid() bool {
	return r.HealthPercent >= 1 && r.HealthPercent <= 100 && r.DelayMS <= MaxRevivalDelayMS
}

func (r RevivalSkills) Validate() error {
	if r.OnDefeat != (RevivalEffect{}) && !r.OnDefeat.valid() {
		return errors.New("invalid on-defeat revival effect")
	}
	if r.Ally != (AllyRevival{}) && (!r.Ally.RevivalEffect.valid() ||
		r.Ally.Range < 1 || r.Ally.Range > 20_000 || r.Ally.CooldownMS < 1 || r.Ally.CooldownMS > MaxRevivalCooldownMS) {
		return errors.New("invalid ally revival skill")
	}
	return nil
}
