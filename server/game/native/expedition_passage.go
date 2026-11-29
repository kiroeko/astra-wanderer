//go:build amd64 && (windows || (linux && cgo))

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
	if fighter.readyTick > e.tick {
		state.MeleeWait = uint32(fighter.readyTick - e.tick)
	}
	if cooldown := e.projectiles.cooldowns[seat]; cooldown.owner == actor && cooldown.until > e.tick {
		state.BowWait = uint32(cooldown.until - e.tick)
	}
	if cooldown := e.projectiles.chargedCooldowns[seat]; cooldown.owner == actor && cooldown.until > e.tick {
		state.ChargedBowWait = uint32(cooldown.until - e.tick)
	}
	return json.Marshal(state)
}

func (e *expedition) restoreSeatTransfer(seat int, actor netcode.ActorID, state combat.PassageCombat) error {
	melee := passageTicks(state.MeleeWait, state.TickRate, e.rate)
	if e.lib.restoreExpeditionPlayer(e.handle, seat, state.Health, melee) != 0 {
		return errors.New("cannot apply expedition passage combat state")
	}
	if bow := passageTicks(state.BowWait, state.TickRate, e.rate); bow > 0 {
		// Admission precedes the first world step in the destination. Both the
		// native melee timer and the Go bow timer start before that same step.
		e.projectiles.cooldowns[seat] = expeditionBowCooldown{owner: actor, until: e.tick - 1 + bow}
	}
	if bow := passageTicks(state.ChargedBowWait, state.TickRate, e.rate); bow > 0 {
		e.projectiles.chargedCooldowns[seat] = expeditionBowCooldown{owner: actor, until: e.tick - 1 + bow}
	}
	return nil
}

func passageTicks(wait, source, target uint32) netcode.Tick {
	return netcode.Tick((uint64(wait)*uint64(target) + uint64(source) - 1) / uint64(source))
}
