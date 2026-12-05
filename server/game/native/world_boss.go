//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/binary"
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type worldBossEntry struct {
	actor  netcode.ActorID
	policy combat.WorldBossEntry
}

func bossResetEvents(events []netcode.WorldEvent, changed []byte) []netcode.WorldEvent {
	if len(changed) == 0 {
		return events
	}
	return append(events, netcode.WorldEvent{Kind: combat.WorldBossResetEvent, ServerData: changed,
		Recipients: &netcode.EventRecipients{Only: []netcode.ActorID{}}})
}

func (w *spatialExpedition) applyBossEntry(entries []worldBossEntry, players []netcode.PlayerInput) []byte {
	var changed []byte
	for _, entry := range entries {
		for _, boss := range w.layout.BossRewards {
			id := uint32(boss.Guard - 1)
			if entry.policy == combat.ResetWorldBossesWithoutWitness && w.hasSpatialBossWitness(id, entry.actor, players) {
				continue
			}
			delete(w.state.GuardHealth, id)
			delete(w.state.GuardCooldowns, id)
			delete(w.state.GuardPositions, id)
			w.resetSpatialGuard(id)
			w.bumpGuardMotion(id)
			if _, warm := w.warmActors[id]; warm {
				w.warmActors[id] = w.guardState(id)
			}
			changed = binary.LittleEndian.AppendUint32(changed, uint32(boss.Guard))
		}
	}
	return changed
}

func (w *spatialExpedition) hasSpatialBossWitness(id uint32, owner netcode.ActorID, players []netcode.PlayerInput) bool {
	position := w.guardPosition(id)
	radius := w.guardAggro[id].LeashRadius
	for _, player := range players {
		seat := w.state.Seats[player.Actor]
		if player.Actor != owner && player.Observing && seat != nil && seat.fighter().Health > 0 &&
			seat.Space == w.regionSpaces[w.guardRegion[id]] && position.Near(seat.Position, radius) {
			return true
		}
	}
	return false
}

func (e *expedition) applyBossEntry(players []netcode.PlayerInput) ([]byte, error) {
	var changed []byte
	for _, entry := range e.bossEntries {
		for _, boss := range e.layout.BossRewards {
			id := uint32(boss.Guard)
			actor, spawn := ArenaNPC+netcode.ActorID(id-1), e.layout.Guards[id-1]
			code := expeditionGuardCode(id)
			instance := e.guardInstances[actor]
			found := slices.IndexFunc(e.npcs[:e.last.npcCount], func(npc expeditionNPC) bool { return npc.code == code })
			point := spawn
			if found >= 0 {
				point = exploration.Point{X: e.npcs[found].fighter.x, Z: e.npcs[found].fighter.z}
			} else if cell, displaced := e.residency.displaced[id]; displaced {
				point = e.residency.parked[cell][id]
			}
			if entry.policy == combat.ResetWorldBossesWithoutWitness && e.hasPlanarBossWitness(entry.actor, point, players) {
				continue
			}
			if err := e.resetPlanarBoss(id, actor, spawn, instance); err != nil {
				return nil, err
			}
			changed = binary.LittleEndian.AppendUint32(changed, id)
		}
	}
	return changed, nil
}

func (e *expedition) hasPlanarBossWitness(owner netcode.ActorID, boss exploration.Point, players []netcode.PlayerInput) bool {
	radius := int64(e.layout.DetectionRange)
	logical := e.rewardSeats[owner]
	for _, player := range players {
		slot := slices.Index(e.players, player.Actor)
		if !player.Observing || player.Actor == owner || logical != 0 && e.rewardSeats[player.Actor] == logical ||
			slot < 0 || e.fighters[slot].health <= 0 {
			continue
		}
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
	if due := e.guardRespawns[instance.RespawnAt]; len(due) != 0 {
		e.guardRespawns[instance.RespawnAt] = slices.DeleteFunc(due, func(candidate netcode.ActorID) bool { return candidate == actor })
	}
	delete(e.hits, actor)
	e.guardInstances[actor] = guardInstance{Revision: instance.Revision + 1}
	return nil
}
