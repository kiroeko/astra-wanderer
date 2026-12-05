//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"errors"
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type guardInstance struct {
	Defeat    netcode.Tick
	RespawnAt netcode.Tick
	Revision  uint32
}

func (e *expedition) isCriticalGuard(guard netcode.ActorID) bool {
	return guard >= ArenaNPC && e.guardKind(uint32(guard-ArenaNPC)+1) == criticalGuard
}

func (e *expedition) guardRespawnDuration(guard netcode.ActorID) netcode.Tick {
	if e.layout.IsWorldBoss(guard) {
		return ^netcode.Tick(0) // Wait for the reward settlement's release signal.
	}
	seconds, permanent := e.layout.GuardRespawn(uint32(guard-ArenaNPC) + 1)
	if permanent {
		return ^netcode.Tick(0)
	}
	return netcode.Tick(seconds) * netcode.Tick(e.rate)
}

func (e *expedition) markGuardDefeat(guard netcode.ActorID) {
	instance := e.guardInstances[guard]
	if !e.isCriticalGuard(guard) {
		duration := e.guardRespawnDuration(guard)
		if duration == 0 {
			return
		}
		instance.RespawnAt = duration
		if duration != ^netcode.Tick(0) {
			instance.RespawnAt = e.tick + duration
			e.guardRespawns[instance.RespawnAt] = append(e.guardRespawns[instance.RespawnAt], guard)
		}
	}
	instance.Defeat = e.tick
	e.guardInstances[guard] = instance
}

func (e *expedition) initializeExpeditionStart(data []byte) error {
	if e.tick != 1 {
		return netcode.ErrInvalidWorldState
	}
	rank, cooldowns, err := e.layout.DecodeRoomStart(data, e.rate)
	if err != nil {
		return err
	}
	if !e.layout.UsesWorldRank() && rank.Level != 1 {
		return netcode.ErrInvalidWorldState
	}
	e.worldRank = rank
	for _, cooldown := range cooldowns {
		if cooldown.Activation != nil {
			e.guardActivations.schedule(cooldown, e.tick, e.rate)
			continue
		}
		guard := ArenaNPC + netcode.ActorID(cooldown.Spawn-1)
		if cooldown.Ticks == exploration.GuardPermanentlyDefeated {
			e.guardInstances[guard] = guardInstance{RespawnAt: ^netcode.Tick(0)}
			continue
		}
		due := e.tick + netcode.Tick(cooldown.Ticks)
		e.guardInstances[guard] = guardInstance{RespawnAt: due}
		e.guardRespawns[due] = append(e.guardRespawns[due], guard)
	}
	return nil
}

func (e *expedition) applyGuardResets(input *netcode.TickInput) ([]netcode.RoomSignalResult, error) {
	due := e.guardRespawns[e.tick]
	if len(input.Signals) == 0 && len(due) == 0 {
		return nil, nil
	}
	slices.Sort(due)
	for _, guard := range due {
		if err := e.resetDefeatedGuard(guard); err != nil {
			return nil, err
		}
	}
	delete(e.guardRespawns, e.tick)
	output := make([]netcode.RoomSignalResult, len(input.Signals))
	changed := len(due) > 0
	for index, signal := range input.Signals {
		if signal.Name == exploration.BossRespawnSignal {
			ordinal, defeat, valid := e.layout.DecodeBossRespawn(signal.Payload)
			output[index].Rejected = !valid
			if !valid {
				continue
			}
			guard := ArenaNPC + netcode.ActorID(ordinal-1)
			instance := e.guardInstances[guard]
			if instance.RespawnAt == 0 || instance.Defeat != defeat {
				continue
			}
			if scheduled := e.guardRespawns[instance.RespawnAt]; len(scheduled) != 0 {
				scheduled = slices.DeleteFunc(scheduled, func(id netcode.ActorID) bool { return id == guard })
				if len(scheduled) == 0 {
					delete(e.guardRespawns, instance.RespawnAt)
				} else {
					e.guardRespawns[instance.RespawnAt] = scheduled
				}
			}
			if err := e.resetDefeatedGuard(guard); err != nil {
				return nil, err
			}
			changed = true
			continue
		}
		if signal.Name == combat.RelocatePlayerSignal {
			moved, err := e.relocatePlayer(signal.Payload, input.Players)
			if err != nil {
				return nil, err
			}
			output[index].Rejected = !moved
			changed = changed || moved
			continue
		}
		if signal.Name == exploration.GuardSpawnActivationSignal {
			gate, valid := e.layout.DecodeGuardActivation(signal.Payload)
			output[index].Rejected = !valid
			if valid {
				e.guardActivations.schedule(gate, e.tick, e.rate)
			}
			continue
		}
		if signal.Name == exploration.WorldRankSignal {
			output[index].Rejected = !e.updateWorldRank(signal.Payload)
			continue
		}
		if signal.Name == combat.ReviveInPlaceSignal {
			applied, err := e.reviveInPlace(signal.Payload)
			if err != nil {
				return nil, err
			}
			output[index].Rejected = !applied
			changed = changed || applied
			continue
		}
		if signal.Name == combat.ActivitySignal {
			updated, err := e.updateActivity(signal.Payload, &input.Seats)
			if err != nil {
				return nil, err
			}
			output[index] = updated
			continue
		}
		if signal.Name != exploration.EncounterResetSignal {
			output[index].Rejected = true
			continue
		}
		defeat, guards, valid := exploration.DecodeEncounterReset(signal.Payload)
		if !valid || defeat >= e.tick || slices.ContainsFunc(guards, func(guard netcode.ActorID) bool { return !e.isCriticalGuard(guard) }) {
			output[index].Rejected = true
			continue
		}
		for _, guard := range guards {
			instance := e.guardInstances[guard]
			if instance.Defeat != defeat {
				continue
			}
			if err := e.resetDefeatedGuard(guard); err != nil {
				return nil, err
			}
			changed = true
		}
	}
	if changed && e.lib.readExpedition(e.handle, &e.last, e.fighters, e.applied, e.npcs, e.events) != 0 {
		return nil, errors.New("cannot read expedition after resetting a defeated guard")
	}
	return output, nil
}

func (e *expedition) resetDefeatedGuard(guard netcode.ActorID) error {
	id := uint32(guard-ArenaNPC) + 1
	spawn := e.layout.Guards[id-1]
	home := e.RecordGrid().ChunkAt(0, spawn.X, spawn.Z)
	rest := &e.residency
	instance := e.guardInstances[guard]
	if instance.Defeat == 0 {
		// A cooldown from a prior room has no corpse to remove.
		delete(e.guardInstances, guard)
		if _, warm := rest.simulated[home]; warm {
			rest.pendingGuards[home] |= ordinaryGuard
		}
		return nil
	}
	var keepAwake uint32
	if _, warm := rest.simulated[home]; warm && e.allowsGuard(id) {
		keepAwake = 1
	}
	status := e.lib.resetExpeditionNPC(e.handle, expeditionGuardCode(id), spawn, keepAwake)
	if status < 0 {
		return fmt.Errorf("cannot reset defeated expedition guard %d", id)
	}
	rest.unparkGuard(id)
	if keepAwake != 0 && status == 1 {
		rest.pendingGuards[home] |= e.guardKind(id)
	}
	delete(e.hits, guard)
	delete(e.guardEngaged, guard)
	e.guardInstances[guard] = guardInstance{Revision: instance.Revision + 1}
	return nil
}
