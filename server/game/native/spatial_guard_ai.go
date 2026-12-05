//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"errors"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type spatialGuardFocus struct {
	Seat, Body netcode.ActorID
}

func spatialGuardAggro(guard spatial.Guard, strike spatial.GuardStrike, body spatial.Cylinder) spatial.GuardAggro {
	if guard.Aggro != nil {
		return *guard.Aggro
	}
	radius := min(32_000, strike.Range+body.Radius)
	return spatial.GuardAggro{Mode: spatial.AggroProximity, Radius: radius, LeashRadius: 2 * radius}
}

func (w *spatialExpedition) guardPosition(id uint32) spatial.Point {
	if point, moved := w.state.GuardPositions[id]; moved {
		return point
	}
	return w.guards[id].Position
}

func (w *spatialExpedition) guardThreatens(seat netcode.ActorID) bool {
	for _, focus := range w.state.GuardFocus {
		if focus.Seat == seat {
			return true
		}
	}
	return false
}

func (w *spatialExpedition) spatialGuardTargets() []spatialGuardTarget {
	var targets []spatialGuardTarget
	for id, seat := range w.state.Seats {
		if seat.Revival.Accident != "" {
			continue
		}
		if active := seat.fighter(); active.Health > 0 {
			targets = append(targets, spatialGuardTarget{active, seat.Position, seat.Space, id, false})
		}
		if seat.Formation != nil {
			for i := range seat.Formation.Bodies {
				body := &seat.Formation.Bodies[i]
				if body.WithdrawUntil != 0 && body.Health > 0 {
					targets = append(targets, spatialGuardTarget{&body.spatialFighter, body.LastPosition, body.LastSpace, id, true})
				}
			}
		}
	}
	return targets
}

func (w *spatialExpedition) advanceSpatialGuardFocus() {
	for id := range w.state.GuardFocus {
		if _, active := w.active[id]; !active {
			w.dropSpatialGuardFocus(id)
		}
	}
	if len(w.active) == 0 {
		return
	}
	targets := w.spatialGuardTargets()
	for _, id := range slices.Sorted(maps.Keys(w.active)) {
		if w.health(id) == 0 || w.guardCombat[id].Damage <= 0 {
			continue
		}
		space := w.regionSpaces[w.guardRegion[id]]
		if w.layout.MonsterExcluded(w.guardPosition(id), space, w.state.BeaconUnlocks) {
			delete(w.state.GuardPositions, id)
			w.bumpGuardMotion(id)
			w.warmActors[id] = w.guardState(id)
		}
		previous, focused := w.state.GuardFocus[id]
		target := w.retainedFocus(id, previous, targets)
		if target == nil {
			target = w.acquireFocus(id, targets)
		}
		if target == nil {
			if focused {
				w.dropSpatialGuardFocus(id)
			}
			continue
		}
		w.setGuardFocus(id, *target)
		w.moveSpatialGuard(id, *target)
	}
}

func (w *spatialExpedition) dropSpatialGuardFocus(id uint32) {
	if w.layout.IsWorldBoss(spatialGuardBase + netcode.ActorID(id)) {
		delete(w.state.GuardFocus, id)
		delete(w.state.GuardEngaged, id)
		return
	}
	w.resetSpatialGuard(id)
}

func (w *spatialExpedition) retainedFocus(id uint32, previous spatialGuardFocus, targets []spatialGuardTarget) *spatialGuardTarget {
	if previous.Seat == 0 {
		return nil
	}
	var active *spatialGuardTarget
	for i := range targets {
		target := &targets[i]
		if target.accountSeat != previous.Seat ||
			!w.guardCanFocus(id, *target, w.guardAggro[id].LeashRadius, false) {
			continue
		}
		if target.body.Actor == previous.Body {
			return target
		}
		if !target.withdrawing {
			active = target
		}
	}
	return active
}

func (w *spatialExpedition) acquireFocus(id uint32, targets []spatialGuardTarget) *spatialGuardTarget {
	rule := w.guardAggro[id]
	var nearest *spatialGuardTarget
	var distance int64
	for i := range targets {
		target := &targets[i]
		if target.withdrawing || rule.Mode == spatial.AggroRetaliate && !slices.Contains(w.state.GuardEngaged[id], target.accountSeat) ||
			!w.guardCanFocus(id, *target, rule.Radius, true) {
			continue
		}
		offset := target.position.Sub(w.guardPosition(id))
		d := int64(offset.X)*int64(offset.X) + int64(offset.Y)*int64(offset.Y) + int64(offset.Z)*int64(offset.Z)
		if nearest == nil || d < distance || d == distance && target.body.Actor < nearest.body.Actor {
			nearest, distance = target, d
		}
	}
	return nearest
}

func (w *spatialExpedition) guardCanFocus(id uint32, target spatialGuardTarget, radius int32, mustSee bool) bool {
	if !w.inGuardRange(id, target.position, target.space, radius) || w.layout.MonsterExcluded(target.position, target.space, w.state.BeaconUnlocks) {
		return false
	}
	return !mustSee || w.guardLineClear(w.guardPosition(id), target.position)
}

func (w *spatialExpedition) inGuardRange(id uint32, position spatial.Point, space uint32, radius int32) bool {
	return space == w.regionSpaces[w.guardRegion[id]] && w.guards[id].Position.Near(position, w.guardAggro[id].LeashRadius) &&
		w.guardPosition(id).Near(position, radius)
}

func (w *spatialExpedition) guardLineClear(from, to spatial.Point) bool {
	eyes := spatial.Point{Y: w.mapDef.Body.Height / 2}
	from, to = from.Add(eyes), to.Add(eyes)
	return !w.guardPathBlocked(from, to, spatial.Cylinder{Radius: 1, Height: 1})
}

func (w *spatialExpedition) guardPathBlocked(from, to spatial.Point, body spatial.Cylinder) bool {
	if w.crossesSpatialDoor(from, to, body, w.worldObjects.active) {
		return true
	}
	var scratch [8]uint32
	if slices.ContainsFunc(w.meleeBlockers.query(body.Bounds(from).Union(body.Bounds(to)), scratch[:0]), func(id uint32) bool {
		return w.lib.cylinderCrosses(from, to, body, w.mapDef.MeleeBlockers[id])
	}) {
		return true
	}
	return slices.ContainsFunc(w.mapDef.Vaults, func(vault spatial.Vault) bool {
		return !(vault.Volume.Contains(from) && vault.Volume.Contains(to)) && w.lib.cylinderCrosses(from, to, body, vault.Volume)
	})
}

func (w *spatialExpedition) setGuardFocus(id uint32, target spatialGuardTarget) {
	if w.state.GuardFocus == nil {
		w.state.GuardFocus = make(map[uint32]spatialGuardFocus)
	}
	if w.state.GuardEngaged == nil {
		w.state.GuardEngaged = make(map[uint32][]netcode.ActorID)
	}
	w.state.GuardFocus[id] = spatialGuardFocus{Seat: target.accountSeat, Body: target.body.Actor}
	if !slices.Contains(w.state.GuardEngaged[id], target.accountSeat) {
		w.state.GuardEngaged[id] = append(w.state.GuardEngaged[id], target.accountSeat)
	}
}

func (w *spatialExpedition) provokeSpatialGuard(id uint32, seat netcode.ActorID, fighter netcode.ActorID) {
	if w.state.GuardFocus[id].Seat != 0 || w.guardCombat[id].Damage <= 0 {
		return
	}
	for _, target := range w.spatialGuardTargets() {
		if target.accountSeat == seat && target.body.Actor == fighter && w.guardCanFocus(id, target, w.guardAggro[id].Radius, true) {
			w.setGuardFocus(id, target)
			return
		}
	}
}

func (w *spatialExpedition) moveSpatialGuard(id uint32, target spatialGuardTarget) {
	rule := w.guardAggro[id]
	if rule.MoveSpeed == 0 {
		return
	}
	from := w.guardPosition(id)
	d := target.position.Sub(from)
	dx, dz := int64(d.X), int64(d.Z)
	length := int64(projectileIntegerSqrt(uint64(dx*dx + dz*dz)))
	if length <= int64(w.guardCombat[id].Range) {
		return
	}
	step := min(length-int64(w.guardCombat[id].Range), int64(rule.MoveSpeed)/int64(w.config.TicksPerSecond))
	to := from.Add(spatial.Point{X: int32(dx * step / length), Z: int32(dz * step / length)})
	space := w.regionSpaces[w.guardRegion[id]]
	if to == from || !w.mapDef.ValidPosition(to) || w.spaceAt(to) != space || !w.guards[id].Position.Near(to, rule.LeashRadius) ||
		w.guardPathBlocked(from, to, w.mapDef.Body) || w.layout.MonsterExclusionTouches(from, to, space, w.state.BeaconUnlocks) {
		return
	}
	if w.state.GuardPositions == nil {
		w.state.GuardPositions = make(map[uint32]spatial.Point)
	}
	w.state.GuardPositions[id] = to
	w.warmActors[id] = w.guardState(id)
}

func (w *spatialExpedition) resetSpatialGuard(id uint32) {
	delete(w.state.GuardFocus, id)
	delete(w.state.GuardEngaged, id)
	if w.health(id) == 0 {
		return
	}
	delete(w.state.GuardEncounters, id)
	delete(w.state.GuardReady, id)
	delete(w.state.GuardHealth, id)
	delete(w.state.GuardContributors, id)
	if _, moved := w.state.GuardPositions[id]; moved {
		w.bumpGuardMotion(id)
	}
	delete(w.state.GuardPositions, id)
	if _, warm := w.warmActors[id]; warm {
		w.warmActors[id] = w.guardState(id)
	}
}

func (w *spatialExpedition) bumpGuardMotion(id uint32) {
	if w.state.GuardMotion == nil {
		w.state.GuardMotion = make(map[uint32]uint32)
	}
	w.state.GuardMotion[id]++
}

func (w *spatialExpedition) validateSpatialGuardFocus(state spatialState) error {
	for id, motion := range state.GuardMotion {
		if int(id) >= len(w.guards) || motion == 0 {
			return errors.New("invalid guard motion checkpoint")
		}
	}
	for id, p := range state.GuardPositions {
		if int(id) >= len(w.guards) || !w.mapDef.ValidPosition(p) || w.spaceAt(p) != w.regionSpaces[w.guardRegion[id]] ||
			!w.guards[id].Position.Near(p, w.guardAggro[id].LeashRadius) {
			return errors.New("invalid guard position checkpoint")
		}
	}
	for id, focus := range state.GuardFocus {
		if int(id) >= len(w.guards) || focus.Seat == 0 || focus.Body == 0 || state.Seats[focus.Seat] == nil ||
			state.GuardUntil[id] < state.Tick || !slices.Contains(state.GuardEngaged[id], focus.Seat) {
			return errors.New("invalid guard focus checkpoint")
		}
	}
	for id, seats := range state.GuardEngaged {
		if state.GuardFocus[id].Seat == 0 || len(seats) == 0 || len(seats) > w.config.MaxPlayers {
			return errors.New("invalid guard participants checkpoint")
		}
		for i, seat := range seats {
			if seat == 0 || state.Seats[seat] == nil || slices.Contains(seats[:i], seat) {
				return errors.New("invalid guard participant in checkpoint")
			}
		}
	}
	return nil
}
