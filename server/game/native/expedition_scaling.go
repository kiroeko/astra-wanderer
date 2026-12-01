//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"errors"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func (e *expedition) updateWorldRank(payload []byte) bool {
	rank, ok := exploration.DecodeWorldRank(payload)
	if !ok || e.layout.EncounterScaling == nil {
		return false
	}
	if rank.Revision > e.worldRank.Revision {
		e.worldRank = rank
		return true
	}
	return rank.Revision < e.worldRank.Revision || rank == e.worldRank
}

func (e *expedition) prepareEncounters(seats []netcode.PlayerInput) error {
	scaling := e.layout.EncounterScaling
	if scaling == nil {
		return nil
	}
	level := e.worldRank.Level
	var count uint32
	for _, seat := range seats {
		// Formation translation supplies just the controlled body of each
		// seat. Pending actions and withdrawing bodies don't add players.
		if seat.Observing {
			count++
		}
	}
	count = max(1, count)
	if e.encounterStrength.level == level && e.encounterStrength.players == count {
		return nil
	}
	health, damage := scaling.CombatPercent(level, count)
	if e.lib.setEncounterStrength(e.handle, level, health, damage) != 0 {
		return errors.New("cannot configure expedition encounter strength")
	}
	e.encounterStrength.level, e.encounterStrength.players = level, count
	return nil
}

func (e *expedition) guardWorldLevel(npc expeditionNPC) uint32 {
	if npc.encounterLevel > 0 {
		return npc.encounterLevel
	}
	return e.worldRank.Level
}
