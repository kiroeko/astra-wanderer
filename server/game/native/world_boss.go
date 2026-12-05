//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func (w *spatialExpedition) resetAbandonedBosses(players []netcode.PlayerInput) {
	for _, boss := range w.layout.BossRewards {
		id := uint32(boss.Guard - 1)
		_, wounded := w.state.GuardHealth[id]
		if w.health(id) == 0 || !wounded && w.state.GuardFocus[id].Seat == 0 || w.hasSpatialBossParticipant(id, players) {
			continue
		}
		w.resetSpatialGuard(id)
	}
}

func (w *spatialExpedition) hasSpatialBossParticipant(id uint32, players []netcode.PlayerInput) bool {
	radius := w.guardAggro[id].LeashRadius
	for _, player := range players {
		seat := w.state.Seats[player.Actor]
		if !player.Observing || seat == nil || seat.fighter().Health <= 0 || seat.Revival.Accident != "" ||
			(!slices.Contains(w.state.GuardContributors[id], player.Actor) && !slices.Contains(w.state.GuardEngaged[id], player.Actor)) {
			continue
		}
		if w.inGuardRange(id, seat.Position, seat.Space, radius) {
			return true
		}
	}
	return false
}

func (e *expedition) resetAbandonedBosses(players []netcode.PlayerInput) error {
	for _, boss := range e.layout.BossRewards {
		id := uint32(boss.Guard)
		actor, spawn := ArenaNPC+netcode.ActorID(id-1), e.layout.Guards[id-1]
		instance := e.guardInstances[actor]
		participants, active := e.hits[actor]
		if !active || instance.Defeat != 0 || instance.RespawnAt != 0 {
			continue
		}
		code := expeditionGuardCode(id)
		found := slices.IndexFunc(e.npcs[:e.last.npcCount], func(npc expeditionNPC) bool { return npc.code == code })
		point := spawn
		if found >= 0 {
			point = exploration.Point{X: e.npcs[found].fighter.x, Z: e.npcs[found].fighter.z}
		} else if cell, displaced := e.residency.displaced[id]; displaced {
			point = e.residency.parked[cell][id]
		}
		if !e.hasPlanarBossParticipant(participants, point, players) {
			if err := e.resetPlanarBoss(id, actor, spawn, instance); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *expedition) hasPlanarBossParticipant(participants map[netcode.ActorID]struct{}, boss exploration.Point, players []netcode.PlayerInput) bool {
	for _, player := range players {
		if !player.Observing {
			continue
		}
		slot := slices.Index(e.players, player.Actor)
		principal := e.rewardSeats[player.Actor]
		if principal == 0 {
			principal = player.Actor
		}
		_, contributed := participants[principal]
		if !contributed || slot < 0 || e.fighters[slot].health <= 0 {
			continue
		}
		radius := int64(max(e.layout.DetectionRange, e.profiles[slot].reach))
		dx, dz := int64(e.fighters[slot].x)-int64(boss.X), int64(e.fighters[slot].z)-int64(boss.Z)
		if dx*dx+dz*dz <= radius*radius {
			return true
		}
	}
	return false
}

func (e *expedition) resetPlanarBoss(id uint32, actor netcode.ActorID, spawn exploration.Point, instance guardInstance) error {
	cell := e.RecordGrid().ChunkAt(0, spawn.X, spawn.Z)
	flags := uint32(2) // Rebuild an active or dormant Boss, including a living one.
	if _, active := e.residency.simulated[cell]; active && e.allowsGuard(id) {
		flags |= 1
	}
	status := e.lib.resetExpeditionNPC(e.handle, expeditionGuardCode(id), spawn, flags)
	if status < 0 {
		return fmt.Errorf("cannot reset expedition Boss %d", id)
	}
	e.residency.unparkGuard(id)
	if flags&1 != 0 && status != 0 {
		e.residency.pendingGuards[cell] |= e.guardKind(id)
	}
	delete(e.hits, actor)
	e.guardInstances[actor] = guardInstance{Revision: instance.Revision + 1}
	return nil
}
