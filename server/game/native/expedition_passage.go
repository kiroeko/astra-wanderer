//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

var _ netcode.SeatTransferWorld = (*expedition)(nil)

func (e *expedition) CaptureSeatTransfer(actor netcode.ActorID) ([]byte, error) {
	seat := slices.Index(e.players, actor)
	if actor == 0 || seat < 0 {
		return nil, netcode.ErrInvalidAdmission
	}
	fighter := e.fighters[seat]
	state := combat.PassageCombat{Health: fighter.health, TickRate: e.rate}
	if ready := e.absoluteNativeTick(fighter.readyTick); ready > e.tick {
		state.MeleeWait = uint32(ready - e.tick)
	}
	for action, states := range e.projectiles.states {
		if ready := states[seat].ready; ready > e.tick {
			if state.ProjectileWait == nil {
				state.ProjectileWait = make(map[uint32]uint32)
			}
			state.ProjectileWait[action] = uint32(ready - e.tick)
		}
	}
	return json.Marshal(state)
}

func (e *expedition) restoreSeatTransfer(seat int, state combat.PassageCombat) error {
	melee := passageTicks(state.MeleeWait, state.TickRate, e.rate)
	if e.lib.restoreExpeditionPlayer(e.handle, seat, state.Health, melee) != 0 {
		return errors.New("cannot apply expedition passage combat state")
	}
	for action, wait := range state.ProjectileWait {
		if e.projectiles.canUse(action, e.projectileGrants[seat]) {
			// Admission happens before the destination's first world step.
			e.projectiles.states[action][seat].ready = e.tick - 1 + passageTicks(wait, state.TickRate, e.rate)
		}
	}
	return nil
}

func passageTicks(wait, source, target uint32) netcode.Tick {
	return netcode.Tick((uint64(wait)*uint64(target) + uint64(source) - 1) / uint64(source))
}
