package combat

import (
	"encoding/binary"
	"fmt"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	ChargePress   byte = 1
	ChargeAim     byte = 2
	ChargeRelease byte = 3

	ChargeCanceledEvent    = 42
	ChargeResistanceStatus = 2
	ChargeResistanceSignal = "combat.charge-resistance"
)

type ChargeRules struct {
	MovePercent uint32       `json:"move_percent,omitempty"`
	Tiers       []ChargeTier `json:"tiers"`
}

type ChargeTier struct {
	HoldMS       uint32 `json:"hold_ms"`
	CooldownMS   uint32 `json:"cooldown_ms"`
	PowerPercent uint32 `json:"power_percent"`
}

func (r *ChargeRules) Validate() error {
	if r == nil {
		return nil
	}
	if len(r.Tiers) == 0 || len(r.Tiers) > 8 || r.MovePercent > 100 {
		return fmt.Errorf("charge rules require one to eight tiers and a movement percentage up to 100")
	}
	var previous uint32
	for _, tier := range r.Tiers {
		if tier.HoldMS <= previous || tier.HoldMS > 60_000 || tier.CooldownMS == 0 || tier.CooldownMS > 600_000 ||
			tier.PowerPercent == 0 || tier.PowerPercent > 1000 {
			return fmt.Errorf("charge tiers require increasing hold times and valid cooldown and power")
		}
		previous = tier.HoldMS
	}
	return nil
}

func (r *ChargeRules) Movement() uint32 {
	if r.MovePercent == 0 {
		return 100
	}
	return r.MovePercent
}

func ChargeTicks(ms, rate uint32) netcode.Tick {
	return netcode.Tick((uint64(ms)*uint64(rate) + 999) / 1000)
}

func (t ChargeTier) Damage(base int32) int32 {
	return int32(max(1, min(1_000_000, int64(base)*int64(t.PowerPercent)/100)))
}

// ChargeState is owned by the active fighter and records the latest valid aim.
// The room's tick controls the tier and the first threshold locks that aim.
type ChargeState struct {
	Started  netcode.Tick
	Sequence uint64
	Aim      [12]byte
}

func (s ChargeState) Tier(rules *ChargeRules, tick netcode.Tick, rate uint32) (int, netcode.Tick) {
	for index, tier := range rules.Tiers {
		next := s.Started + ChargeTicks(tier.HoldMS, rate)
		if tick < next {
			return index, next
		}
	}
	return len(rules.Tiers), 0
}

// Input resolves only the hold lifecycle. The caller checks eligibility, aim
// and cooldown, and owns the effects of a successful release.
func (s *ChargeState) Input(rules *ChargeRules, tick netcode.Tick, rate uint32, sequence uint64, phase byte, aim []byte) (int, bool) {
	if phase == ChargePress && s.Started == 0 {
		*s = ChargeState{Started: tick, Sequence: sequence}
		copy(s.Aim[:], aim)
		return 0, true
	}
	if s.Started == 0 || phase != ChargeAim && phase != ChargeRelease {
		return 0, false
	}
	tier, _ := s.Tier(rules, tick, rate)
	if tier == 0 {
		copy(s.Aim[:], aim)
	}
	return tier, true
}

func (s ChargeState) Interrupted(rules *ChargeRules, tick netcode.Tick, rate uint32, health int32, resistant bool) bool {
	if s.Started == 0 {
		return false
	}
	tier, _ := s.Tier(rules, tick, rate)
	return health <= 0 || tier > 0 && !resistant
}

func (s ChargeState) View(action uint32, rules *ChargeRules, tick netcode.Tick, rate uint32) *ChargeView {
	tier, next := s.Tier(rules, tick, rate)
	movement := uint32(100)
	if tier != 0 {
		movement = rules.Movement()
	}
	return &ChargeView{Action: action, StartedTick: uint64(s.Started), Tier: uint32(tier), NextTierTick: uint64(next), MovePercent: movement}
}

func (s ChargeState) Canceled(seat, body netcode.ActorID, action uint32) netcode.WorldEvent {
	event := netcode.WorldEvent{Kind: ChargeCanceledEvent, Source: body, Payload: binary.LittleEndian.AppendUint32(nil, action),
		Recipients: &netcode.EventRecipients{Only: []netcode.ActorID{seat}}}
	if s.Sequence != 0 {
		event.Origin = (netcode.Command{Actor: seat, Sequence: s.Sequence}).PredictionOrigin(0)
	}
	return event
}

type ChargeResistanceUpdate struct {
	Seat        netcode.ActorID `json:"seat"`
	Body        netcode.ActorID `json:"body"`
	RemainingMS uint32          `json:"remaining_ms"`
}
