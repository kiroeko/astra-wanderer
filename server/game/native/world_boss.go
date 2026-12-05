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
	return hasBossParticipant(players, func(actor netcode.ActorID) bossParticipation {
		seat := w.state.Seats[actor]
		if seat == nil || seat.fighter().Health <= 0 || seat.Revival.Accident != "" {
			return bossParticipation{}
		}
		return bossParticipation{living: true, contributed: slices.Contains(w.state.GuardContributors[id], actor),
			engaged: slices.Contains(w.state.GuardEngaged[id], actor), inRange: w.inGuardRange(id, seat.Position, seat.Space, radius)}
	})
}

type bossParticipation struct {
	living, contributed, engaged, inRange bool
}

func hasBossParticipant(players []netcode.PlayerInput, observe func(netcode.ActorID) bossParticipation) bool {
	for _, player := range players {
		if player.Observing {
			p := observe(player.Actor)
			if p.living && (p.contributed || p.engaged) && p.inRange {
				return true
			}
		}
	}
	return false
}

func (e *expedition) resetAbandonedBosses(players []netcode.PlayerInput) error {
	for _, boss := range e.layout.BossRewards {
		id := uint32(boss.Guard)
		actor, spawn := ArenaNPC+netcode.ActorID(id-1), e.layout.Guards[id-1]
		instance := e.guardInstances[actor]
		participants, engaged := e.hits[actor], e.bossEngaged[actor]
		if len(participants) == 0 && len(engaged) == 0 || instance.Defeat != 0 || instance.RespawnAt != 0 {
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
		if !e.hasPlanarBossParticipant(participants, engaged, point, players) {
			if err := e.resetPlanarBoss(id, actor, spawn, instance); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *expedition) hasPlanarBossParticipant(participants, engaged map[netcode.ActorID]struct{}, boss exploration.Point, players []netcode.PlayerInput) bool {
	return hasBossParticipant(players, func(actor netcode.ActorID) bossParticipation {
		slot := slices.Index(e.players, actor)
		if slot < 0 || e.fighters[slot].health <= 0 {
			return bossParticipation{}
		}
		principal := e.rewardSeats[actor]
		if principal == 0 {
			principal = actor
		}
		_, contributed := participants[principal]
		_, targeted := engaged[principal]
		position := netcode.ActorState{X: e.fighters[slot].x, Z: e.fighters[slot].z}
		radius := max(e.layout.DetectionRange, e.profiles[slot].reach)
		return bossParticipation{living: true, contributed: contributed, engaged: targeted, inRange: exploration.WithinRadius(boss, position, radius)}
	})
}

// The planar simulator reports target selection when the guard starts an
// attack. Keep that evidence separate from damage and kill credit.
func (e *expedition) recordBossEngagement(event netcode.WorldEvent) {
	if event.Target == 0 || event.Target >= ArenaNPC || !e.layout.IsWorldBoss(event.Source) ||
		event.Kind != ArenaWindupEvent && event.Kind != ArenaHitEvent {
		return
	}
	actor := e.rewardSeats[event.Target]
	if actor == 0 {
		actor = event.Target
	}
	if e.bossEngaged == nil {
		e.bossEngaged = make(map[netcode.ActorID]map[netcode.ActorID]struct{})
	}
	if e.bossEngaged[event.Source] == nil {
		e.bossEngaged[event.Source] = make(map[netcode.ActorID]struct{})
	}
	e.bossEngaged[event.Source][actor] = struct{}{}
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
	delete(e.bossEngaged, actor)
	e.guardInstances[actor] = guardInstance{Revision: instance.Revision + 1}
	return nil
}
