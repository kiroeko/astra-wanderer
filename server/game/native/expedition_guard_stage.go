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

func (e *expedition) validGuardStage(stage *combat.GuardStage) bool {
	if stage == nil {
		return true
	}
	if !stage.Valid() || len(stage.Enabled) > (len(e.layout.Guards)+7)/8 {
		return false
	}
	for id := len(e.layout.Guards) + 1; id <= len(stage.Enabled)*8; id++ {
		if stage.Allows(uint32(id)) {
			return false
		}
	}
	return true
}

func (e *expedition) allowsGuard(id uint32) bool {
	return !e.guardsHeld && (e.guardStage == nil || e.guardStage.Allows(id))
}

func (e *expedition) stageGuardAdmissions(seats []netcode.SeatChange) error {
	for _, seat := range seats {
		if !seat.Join || len(seat.Initial) == 0 {
			continue
		}
		_, profile, err := decodePlayerProfile(seat.Initial)
		if err != nil {
			return err
		}
		if policy := profile.Activity; policy != nil && policy.GuardStage != nil {
			if !e.validGuardStage(policy.GuardStage) {
				return netcode.ErrInvalidAdmission
			}
			if err := e.setGuardStage(policy.GuardStage, policy.Revision); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *expedition) setGuardStage(stage *combat.GuardStage, revision uint64) error {
	if revision < e.guardStageRevision {
		return nil
	}
	e.guardStageRevision = revision
	previous := e.guardStage
	if stage == nil && previous == nil || stage != nil && previous != nil && slices.Equal(stage.Enabled, previous.Enabled) {
		return nil
	}
	e.guardStage = stage
	grid := e.RecordGrid()
	parked := false
	for _, npc := range e.npcs[:e.last.npcCount] {
		id := uint32(e.actorID(npc.code)-ArenaNPC) + 1
		if e.allowsGuard(id) {
			continue
		}
		if e.lib.parkExpeditionNPC(e.handle, npc.code) != 0 {
			return fmt.Errorf("cannot park expedition guard %d for quest stage", id)
		}
		point := exploration.Point{X: npc.fighter.x, Z: npc.fighter.z}
		spawn := e.layout.Guards[id-1]
		e.residency.recordParkedGuard(id, point, grid.ChunkAt(0, spawn.X, spawn.Z), grid.ChunkAt(0, point.X, point.Z))
		parked = true
	}
	if parked && e.lib.readExpedition(e.handle, &e.last, e.fighters, e.applied, e.npcs, e.events) != 0 {
		return errors.New("cannot refresh the expedition frame after a quest stage change")
	}
	for cell := range e.residency.simulated {
		e.residency.pendingGuards[cell] |= criticalGuard | ordinaryGuard
	}
	return nil
}
