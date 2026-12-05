//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func (e *expedition) guardFocusSeat(guard expeditionNPC) netcode.ActorID {
	if guard.fighter.focusTargetPlusOne == 0 {
		return 0
	}
	body := e.actorID(guard.fighter.focusTargetPlusOne - 1)
	if seat := e.rewardSeats[body]; seat != 0 {
		return seat
	}
	return body
}

func (e *expedition) recordGuardEngagement(guard expeditionNPC) {
	seat := e.guardFocusSeat(guard)
	if seat == 0 {
		return
	}
	id := e.actorID(guard.code)
	if e.guardEngaged[id] == nil {
		e.guardEngaged[id] = make(map[netcode.ActorID]struct{})
	}
	e.guardEngaged[id][seat] = struct{}{}
}

func (e *expedition) resetIdlePlanarGuards(frame *netcode.Frame) error {
	if e.layout.Dungeon != nil || e.layout.Home || len(e.guardEngaged) == 0 {
		return nil
	}
	changed := false
	for _, guard := range e.npcs[:e.last.npcCount] {
		id := e.actorID(guard.code)
		if guard.fighter.health <= 0 || e.guardFocusSeat(guard) != 0 || len(e.guardEngaged[id]) == 0 || e.layout.IsWorldBoss(id) {
			continue
		}
		if e.isCriticalGuard(id) {
			delete(e.guardEngaged, id)
			continue
		}
		ordered := uint32(id-ArenaNPC) + 1
		if err := e.resetPlanarEncounter(ordered, id, e.layout.Guards[ordered-1], e.guardInstances[id]); err != nil {
			return err
		}
		changed = true
	}
	if changed {
		if e.lib.readExpedition(e.handle, &e.last, e.fighters, e.applied, e.npcs, e.events) != 0 {
			return errors.New("cannot read expedition after clearing guard focus")
		}
		frame.Actors = e.frameActors()
	}
	return nil
}
