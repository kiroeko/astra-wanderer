//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func (s *spatialSeat) allowsActivity(point spatial.Point) bool {
	return s.Activity == nil || s.Activity.Bounds == nil || s.Activity.Bounds.ContainsPosition(point.X, point.Y, point.Z)
}

func (w *spatialExpedition) relocateSpatialPlayer(payload []byte) bool {
	var move combat.PlayerRelocation
	if json.Unmarshal(payload, &move) != nil || move.Actor == 0 {
		return false
	}
	point := spatial.Point(move.Position)
	for id, seat := range w.state.Seats {
		body := seat.fighter()
		actor, revision := id, seat.DefaultMotion
		if seat.Formation != nil {
			active := seat.Formation.Bodies[seat.Formation.Active]
			actor, revision = active.Actor, active.Motion
		}
		if actor != move.Actor || revision != move.Revision {
			continue
		}
		if body.Health <= 0 || !seat.allowsActivity(point) || !w.allowsPosition(point, point, seat) {
			return false
		}
		seat.Position, seat.Space, seat.LandingTick = point, w.spaceAt(point), w.state.Tick
		if seat.Formation != nil {
			seat.Formation.Bodies[seat.Formation.Active].Motion++
		} else {
			seat.DefaultMotion++
		}
		return true
	}
	return false
}

func (w *spatialExpedition) validSpatialActivity(policy *combat.ActivityPolicy) bool {
	return policy == nil || (policy.Bounds == nil || policy.Bounds.Valid() && policy.Bounds.UsesHeight()) &&
		policy.GuardStage.ValidFor(len(w.guards))
}

func (w *spatialExpedition) updateSpatialActivity(payload []byte) netcode.RoomSignalResult {
	var update combat.ActivityUpdate
	if json.Unmarshal(payload, &update) != nil || update.Seat == 0 || !w.validSpatialActivity(&update.Policy) {
		return netcode.RoomSignalResult{Rejected: true}
	}
	seat := w.state.Seats[update.Seat]
	if seat == nil {
		return combat.ProjectionSeatGone()
	}
	if update.Landing != nil && (seat.Activity == nil || seat.Activity.Revision < update.Policy.Revision) {
		point := spatial.Point(*update.Landing)
		if !w.allowsPosition(point, point, seat) {
			return netcode.RoomSignalResult{Rejected: true}
		}
		seat.Position, seat.Space = point, w.spaceAt(point)
		if form := seat.Formation; form != nil {
			form.Bodies[form.Active].Motion++
		} else {
			seat.DefaultMotion++
		}
	}
	if seat.Activity == nil || seat.Activity.Revision <= update.Policy.Revision {
		seat.Activity = &update.Policy
		w.setSpatialGuardStage(update.Policy.GuardStage, update.Policy.Revision)
	}
	return netcode.RoomSignalResult{}
}

func (w *spatialExpedition) allowsSpatialGuard(id uint32) bool {
	return w.state.GuardCooldowns[id] != ^netcode.Tick(0) && w.state.GuardActivations.allows(id+1) &&
		(w.state.GuardStage == nil || w.state.GuardStage.Allows(id+1))
}

func (w *spatialExpedition) setSpatialGuardStage(stage *combat.GuardStage, revision uint64) {
	if revision < w.state.GuardStageRevision {
		return
	}
	w.state.GuardStage, w.state.GuardStageRevision = stage, revision
	for id := range w.warmActors {
		if !w.allowsSpatialGuard(id) {
			delete(w.warmActors, id)
			delete(w.state.GuardUntil, id)
			delete(w.active, id)
		}
	}
}
