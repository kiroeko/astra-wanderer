// Package combat describes the game data consumed by the native combat worlds.
package combat

import (
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

const (
	MeleeAction                 = 1
	MinProjectileAction         = 8 // Lower action IDs belong to other combat commands.
	MaxProjectileActions        = 8
	MaxFighterProjectileActions = 2
	MaxSpatialMeleeActions      = 32
)

// PlayerProfile carries the attributes understood by the current native
// combat worlds. An absent value uses the world's authored default.
type PlayerProfile struct {
	Spawn             *SpawnPosition    `json:"spawn,omitempty"`
	SpawnY            int32             `json:"spawn_y,omitempty"`
	Attributes        FighterAttributes `json:"attributes,omitzero"`
	Passage           *PassageCombat    `json:"passage,omitempty"`
	Activity          *ActivityPolicy   `json:"activity,omitempty"`
	Health            *int32            `json:"health,omitempty"`
	Campaign          bool              `json:"campaign,omitempty"`
	CampaignPrincipal string            `json:"campaign_principal,omitempty"`
	WorldBossEntry    WorldBossEntry    `json:"world_boss_entry,omitempty"`
	Element           AttackElement     `json:"attack_element,omitempty"`
	// ProjectileActions comes from the admitted character's authored template.
	ProjectileActions     []uint32            `json:"projectile_actions,omitempty"`
	MeleeDamageBonus      int32               `json:"melee_damage_bonus,omitempty"`
	RangedDamageBonus     int32               `json:"ranged_damage_bonus,omitempty"`
	ProjectileDamageBonus map[uint32]int32    `json:"projectile_damage_bonus,omitempty"`
	Formation             *FormationAdmission `json:"formation,omitempty"`
}

func (p *PlayerProfile) AddActionDamage(action uint32, damage int32) {
	if damage == 0 {
		return
	}
	if action == MeleeAction {
		p.MeleeDamageBonus = min(1_000_000, p.MeleeDamageBonus+damage)
		return
	}
	if p.ProjectileDamageBonus == nil {
		p.ProjectileDamageBonus = make(map[uint32]int32)
	}
	p.ProjectileDamageBonus[action] = min(1_000_000, p.ProjectileDamageBonus[action]+damage)
}

func (p PlayerProfile) ActionDamageBonus(action uint32) int32 {
	if action == MeleeAction {
		return p.MeleeDamageBonus
	}
	return p.ProjectileDamageBonus[action]
}

// PassageCombat is generated solely by the expedition authority at a source
// departure. It is transient admission data, not a character save or client
// request field. Cooldown durations use the source clock until arrival.
type PassageCombat struct {
	Health         int32             `json:"health"`
	TickRate       uint32            `json:"tick_rate"`
	MeleeWait      uint32            `json:"melee_wait,omitempty"`
	ProjectileWait map[uint32]uint32 `json:"projectile_wait,omitempty"`
	ActionWait     map[uint32]uint32 `json:"action_wait,omitempty"`
}

func (p PassageCombat) Validate() error {
	if p.Health < 0 || p.Health > 1_000_000 || p.TickRate < 1 || p.TickRate > 240 ||
		len(p.ProjectileWait) > MaxProjectileActions || len(p.ActionWait) > MaxSpatialMeleeActions+MaxProjectileActions {
		return errors.New("invalid transferred combat state")
	}
	for action, ticks := range p.ProjectileWait {
		if action < MinProjectileAction || ticks == 0 || ticks > p.TickRate*600 {
			return errors.New("invalid transferred projectile cooldown")
		}
	}
	for action, ticks := range p.ActionWait {
		if action == 0 || ticks == 0 || ticks > p.TickRate*660 {
			return errors.New("invalid transferred action cooldown")
		}
	}
	return nil
}

func ValidateProjectileActions(actions []uint32) error {
	if len(actions) > MaxProjectileActions {
		return errors.New("too many projectile grants")
	}
	for i, action := range actions {
		if action < MinProjectileAction || i > 0 && actions[i-1] >= action {
			return errors.New("projectile grants must be sorted, unique action IDs starting at 8")
		}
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

func (a FighterAttributes) Clone() FighterAttributes {
	copyValue := func(value *int32) *int32 {
		if value == nil {
			return nil
		}
		copy := *value
		return &copy
	}
	return FighterAttributes{
		MaxHealth: copyValue(a.MaxHealth), MoveSpeed: copyValue(a.MoveSpeed),
		Damage: copyValue(a.Damage), Range: copyValue(a.Range),
	}
}

// Effective supplies the gameplay defaults before a fighter enters the native
// simulation. Explicit zeros on authored attributes remain meaningful.
func (a FighterAttributes) Effective() FighterAttributes {
	fill := func(value *int32, fallback int32) *int32 {
		if value != nil {
			return value
		}
		return &fallback
	}
	return FighterAttributes{
		MaxHealth: fill(a.MaxHealth, 200), MoveSpeed: fill(a.MoveSpeed, 80),
		Damage: fill(a.Damage, 10), Range: fill(a.Range, 1_000),
	}
}

func (p PlayerProfile) Validate() error {
	if !p.Element.Valid() {
		return errors.New("invalid attack element")
	}
	if p.CampaignPrincipal != "" && (!p.Campaign || !keys.Valid(p.CampaignPrincipal, 64)) {
		return errors.New("invalid beacon visit principal")
	}
	if p.WorldBossEntry > ResetWorldBossesWithoutWitness || p.WorldBossEntry != KeepWorldBosses && p.CampaignPrincipal == "" {
		return errors.New("invalid world Boss entry policy")
	}
	if p.Formation != nil {
		if err := p.Formation.Validate(); err != nil {
			return err
		}
	}
	if p.Health != nil && (*p.Health < 0 || *p.Health > 1_000_000) {
		return errors.New("invalid saved health")
	}
	if p.Activity != nil && p.Activity.Bounds != nil && !p.Activity.Bounds.Valid() {
		return errors.New("invalid actor activity bounds")
	}
	if p.Activity != nil && p.Activity.GuardStage != nil && !p.Activity.GuardStage.Valid() {
		return errors.New("invalid actor guard stage")
	}
	if err := ValidateProjectileActions(p.ProjectileActions); err != nil {
		return err
	}
	if p.MeleeDamageBonus < 0 || p.MeleeDamageBonus > 1_000_000 || p.RangedDamageBonus < 0 || p.RangedDamageBonus > 1_000_000 {
		return errors.New("ranged damage bonus is outside the supported range")
	}
	if len(p.ProjectileDamageBonus) > MaxProjectileActions {
		return errors.New("too many projectile damage bonuses")
	}
	for action, bonus := range p.ProjectileDamageBonus {
		if action < MinProjectileAction || bonus < 1 || bonus > 1_000_000 {
			return errors.New("invalid projectile damage bonus")
		}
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
