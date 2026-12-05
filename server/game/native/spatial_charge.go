//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func (w *spatialExpedition) chargeRules(action uint32) *combat.ChargeRules {
	if attack, found := w.attacks[action]; found {
		return attack.Hold
	}
	return w.layout.RangedSkills[action].Hold
}

// The caller runs this only after authenticating the current controlled body
// and checking the action's aim and grant.
func (w *spatialExpedition) spatialChargeInput(command netcode.Command, body *spatialFighter, aimBytes int) (
	aim []byte, tier int, release bool, applied bool,
) {
	action, payload := command.Kind, command.Payload
	hold := body.Holds[action]
	if len(payload) == aimBytes {
		return payload, 0, hold.Started == 0, hold.Started == 0
	}
	rules := w.chargeRules(action)
	if rules == nil || len(payload) != aimBytes+1 {
		return nil, 0, false, false
	}
	phase := payload[aimBytes]
	if phase == combat.ChargePress && body.Ready[action] > w.state.Tick {
		return nil, 0, false, false
	}
	tier, applied = hold.Input(rules, w.state.Tick, w.config.TicksPerSecond, command.Sequence, phase, payload[:aimBytes])
	if !applied {
		return nil, 0, false, false
	}
	if phase == combat.ChargeRelease {
		delete(body.Holds, action)
		return hold.Aim[:aimBytes], tier, true, true
	}
	if body.Holds == nil {
		body.Holds = make(map[uint32]combat.ChargeState)
	}
	body.Holds[action] = hold
	return nil, 0, false, true
}

func chargedTiming(rules *combat.ChargeRules, tier int, cooldown uint32, damage int32) (uint32, int32) {
	if tier == 0 {
		return cooldown, damage
	}
	selected := rules.Tiers[tier-1]
	return selected.CooldownMS, selected.Damage(damage)
}

func actionPayloads(aimBytes int, hold *combat.ChargeRules) []int {
	if hold != nil {
		return []int{aimBytes, aimBytes + 1}
	}
	return []int{aimBytes}
}

func (w *spatialExpedition) interruptSpatialCharges(seat netcode.ActorID, body *spatialFighter, force bool, frame *netcode.Frame) {
	for _, action := range slices.Sorted(maps.Keys(body.Holds)) {
		hold := body.Holds[action]
		if force || hold.Interrupted(w.chargeRules(action), w.state.Tick, w.config.TicksPerSecond, body.Health, body.ResistChargeUntil > w.state.Tick) {
			delete(body.Holds, action)
			frame.Events = append(frame.Events, hold.Canceled(seat, body.Actor, action))
		}
	}
}

func (w *spatialExpedition) spatialChargeView(body *spatialFighter) (views []*combat.ChargeView, move uint32) {
	move = 100
	for _, action := range slices.Sorted(maps.Keys(body.Holds)) {
		view := body.Holds[action].View(action, w.chargeRules(action), w.state.Tick, w.config.TicksPerSecond)
		views = append(views, view)
		move = min(move, view.MovePercent)
	}
	return views, move
}

func (w *spatialExpedition) updateChargeResistance(payload []byte) bool {
	var update combat.ChargeResistanceUpdate
	if !w.mapDef.ChargeResistance || json.Unmarshal(payload, &update) != nil || update.RemainingMS > 60_000 {
		return false
	}
	seat := w.state.Seats[update.Seat]
	if seat == nil || seat.fighter().Actor != update.Body || seat.fighter().Health <= 0 {
		return false
	}
	body := seat.fighter()
	body.ResistChargeUntil = w.state.Tick + combat.ChargeTicks(update.RemainingMS, w.config.TicksPerSecond)
	return true
}

func (w *spatialExpedition) validateSpatialChargeState(state spatialState) error {
	validate := func(body *spatialFighter, profile combat.PlayerProfile, active bool) bool {
		if body.ResistChargeUntil > state.Tick+combat.ChargeTicks(60_000, w.config.TicksPerSecond) ||
			!w.mapDef.ChargeResistance && body.ResistChargeUntil != 0 || !active && len(body.Holds) != 0 {
			return false
		}
		for action, hold := range body.Holds {
			if w.chargeRules(action) == nil || hold.Started == 0 || hold.Started > state.Tick || body.Health <= 0 ||
				body.Ready[action] > hold.Started {
				return false
			}
			if _, melee := w.attacks[action]; melee {
				if hold.Aim[0] > 3 {
					return false
				}
			} else if skill := w.layout.RangedSkills[action]; !w.canUseSpatialProjectile(action, profile) {
				return false
			} else if _, valid := spatialProjectileVelocity(skill.Speed, w.config.TicksPerSecond, hold.Aim[:]); !valid {
				return false
			}
		}
		return true
	}
	for _, seat := range state.Seats {
		if form := seat.Formation; form != nil {
			for i := range form.Bodies {
				body := &form.Bodies[i]
				if !validate(&body.spatialFighter, body.Profile, i == form.Active) {
					return errors.New("invalid formation charge in spatial checkpoint")
				}
			}
			for _, body := range form.Benched {
				if !validate(&body.spatialFighter, body.Profile, false) {
					return errors.New("invalid benched charge in spatial checkpoint")
				}
			}
		} else if !validate(&seat.DefaultFighter, seat.DefaultProfile, true) {
			return errors.New("invalid player charge in spatial checkpoint")
		}
	}
	return nil
}
