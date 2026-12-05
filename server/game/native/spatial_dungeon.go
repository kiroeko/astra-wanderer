//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func spatialGuardTuning(layout *exploration.Layout, id uint32, guard *spatial.Guard) spatial.GuardStrike {
	tuning := spatial.GuardStrike{Damage: 8, Range: 900, CooldownMS: 1000}
	if guard.Strike != nil {
		tuning = *guard.Strike
	}
	rule := layout.Dungeon
	if rule == nil {
		return tuning
	}
	profile := rule.GuardProfiles[id+1]
	if profile.MaxHealth != nil {
		guard.Health = *profile.MaxHealth
	}
	if profile.Damage != nil {
		tuning.Damage = *profile.Damage
	}
	if profile.Range != nil {
		tuning.Range = *profile.Range
	}
	scale := func(base int32, percent uint32) int32 {
		return int32(min(1_000_000, int64(base)*int64(max(100, percent))/100))
	}
	guard.Health = scale(guard.Health, rule.GuardHealthPercent)
	tuning.Damage = scale(tuning.Damage, rule.GuardDamagePercent)
	return tuning
}

func (w *spatialExpedition) applySpatialSignals(input netcode.TickInput) []netcode.RoomSignalResult {
	results := make([]netcode.RoomSignalResult, len(input.Signals))
	state := w.state.Dungeon
	for i, signal := range input.Signals {
		switch signal.Name {
		case combat.GrowthSignal:
			results[i] = w.updateSpatialGrowth(signal.Payload)
		case combat.ActivitySignal:
			results[i].Rejected = !w.updateSpatialActivity(signal.Payload)
		case exploration.WorldRankSignal:
			rank, valid := exploration.DecodeWorldRank(signal.Payload)
			if !w.layout.UsesWorldRank() || !valid {
				results[i].Rejected = true
			} else if rank.Revision > w.state.WorldRank.Revision {
				w.state.WorldRank = rank
			}
		case exploration.GuardSpawnActivationSignal:
			gate, valid := w.layout.DecodeGuardActivation(signal.Payload)
			results[i].Rejected = !valid
			if valid {
				w.state.GuardActivations.schedule(gate, input.Tick, w.config.TicksPerSecond)
			}
		case combat.DungeonInteractSignal:
			results[i].Rejected = !w.spatialDungeonInteraction(signal.Payload, input.Players)
		case combat.ReviveInPlaceSignal:
			results[i].Rejected = !w.reviveSpatialFormation(signal.Payload)
		case combat.RelocatePlayerSignal:
			results[i].Rejected = !w.relocateSpatialPlayer(signal.Payload)
		case combat.EditFormationSignal:
			results[i] = w.editSpatialFormation(signal.Payload)
		case combat.DungeonReturnSignal:
			reason := string(signal.Payload)
			if !state.mayReturn(reason) {
				results[i].Rejected = true
				continue
			}
			state.returnNow(reason)
			w.stopSpatialDungeonGuards()
		default:
			results[i].Rejected = true
		}
	}
	return results
}

func (w *spatialExpedition) spatialDungeonInteraction(payload []byte, players []netcode.PlayerInput) bool {
	var use combat.DungeonInteraction
	if !readDungeonInteraction(payload, players, &use) {
		return false
	}
	seat := w.state.Seats[use.Seat]
	if seat == nil || seat.fighter().Health == 0 {
		return false
	}
	reach := func(point spatial.Point, radius int32) bool {
		return w.mapDef.CanInteract(seat.Position, point, seat.Space, radius)
	}
	switchSlot := func(slot int) bool {
		return seat.Formation != nil && (seat.Formation.Active == slot || w.switchFighter(seat, slot))
	}
	return w.state.Dungeon.interact(w.layout.Dungeon, use, seat.fighter().Actor, reach, switchSlot)
}

func (w *spatialExpedition) advanceDungeon(input netcode.TickInput, frame *netcode.Frame) error {
	state := w.state.Dungeon
	if state == nil {
		if w.layout.SpatialCampaign {
			w.strikeSpatialGuards(frame)
		}
		return nil
	}
	var alive []netcode.ActorID
	if state.Phase == combat.DungeonFighting {
		w.strikeSpatialGuards(frame)
		for _, id := range slices.Sorted(maps.Keys(w.state.Seats)) {
			if w.state.Seats[id].alive() {
				alive = append(alive, id)
			}
		}
	}
	stop, err := state.progress(w.layout.Dungeon, input.Tick, w.config.TicksPerSecond, alive, frame)
	if stop {
		w.stopSpatialDungeonGuards()
	}
	return err
}

func (w *spatialExpedition) stopSpatialDungeonGuards() {
	clear(w.state.Resident)
	clear(w.state.GuardUntil)
	clear(w.state.GuardReady)
	clear(w.warmActors)
	clear(w.active)
}

type spatialGuardTarget struct {
	body     *spatialFighter
	seat     *spatialSeat
	position spatial.Point
	space    uint32
}

func (w *spatialExpedition) spatialExplorationThreat(id netcode.ActorID, seat *spatialSeat) (threatened, boss bool) {
	if w.state.Dungeon != nil || w.layout.Home {
		return false, false
	}
	targets := []spatialGuardTarget{{body: seat.fighter(), seat: seat, position: seat.Position, space: seat.Space}}
	for guard := range w.active {
		tuning := w.guardCombat[guard]
		if w.health(guard) <= 0 {
			continue
		}
		point := w.guards[guard].Position
		volume := spatial.Between(point, point.Add(spatial.Point{Y: w.mapDef.Body.Height})).Expand(tuning.Range, 0, tuning.Range)
		near := tuning.Damage != 0 && tuning.Range != 0 && closestSpatialGuardTarget(w, targets, point, volume, w.regionSpaces[w.guardRegion[guard]]) != nil
		threatened = threatened || near
		if w.layout.IsWorldBoss(spatialGuardBase + netcode.ActorID(guard)) {
			boss = boss || near || slices.Contains(w.state.GuardContributors[guard], id)
		}
	}
	return threatened || boss, boss
}

func (w *spatialExpedition) strikeSpatialGuards(frame *netcode.Frame) {
	if len(w.active) == 0 {
		return
	}
	var targets []spatialGuardTarget
	for _, seat := range w.state.Seats {
		if active := seat.fighter(); active.Health > 0 {
			targets = append(targets, spatialGuardTarget{active, seat, seat.Position, seat.Space})
		}
		if seat.Formation != nil {
			for i := range seat.Formation.Bodies {
				body := &seat.Formation.Bodies[i]
				if body.WithdrawUntil != 0 && body.Health > 0 {
					targets = append(targets, spatialGuardTarget{&body.spatialFighter, seat, body.LastPosition, body.LastSpace})
				}
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(w.active)) {
		tuning := w.guardCombat[id]
		if tuning.Damage == 0 || tuning.Range == 0 || w.health(id) == 0 || w.state.GuardReady[id] > w.state.Tick {
			continue
		}
		guard := w.guards[id]
		space := w.regionSpaces[w.guardRegion[id]]
		hitbox := spatial.Between(guard.Position, guard.Position.Add(spatial.Point{Y: w.mapDef.Body.Height})).
			Expand(tuning.Range, 0, tuning.Range)
		closest := closestSpatialGuardTarget(w, targets, guard.Position, hitbox, space)
		if closest == nil {
			continue
		}
		w.lockSpatialGuardEncounter(id)
		power := tuning.Damage
		if encounter, locked := w.state.GuardEncounters[id]; locked {
			power = encounter.Damage
		}
		damage := min(closest.body.Health, power)
		closest.body.Health -= damage
		closest.seat.LastCombat = w.state.Tick
		w.state.GuardReady[id] = w.state.Tick + w.residencyTicks(tuning.CooldownMS)
		frame.Events = append(frame.Events, netcode.WorldEvent{Kind: ArenaHitEvent, Source: spatialGuardBase + netcode.ActorID(id),
			Target: closest.body.Actor, Value: damage})
	}
}

func closestSpatialGuardTarget(w *spatialExpedition, targets []spatialGuardTarget, point spatial.Point, hitbox spatial.Box,
	space uint32) *spatialGuardTarget {
	var closest *spatialGuardTarget
	var distance int64
	for i := range targets {
		target := &targets[i]
		if target.body.Health == 0 || target.space != space || !w.lib.cylinderOverlaps(target.position, w.mapDef.Body, hitbox) ||
			w.crossesSpatialDoor(point, target.position, spatial.Cylinder{Radius: 1, Height: 1}, w.worldObjects.active) ||
			slices.ContainsFunc(w.mapDef.Vaults, func(vault spatial.Vault) bool {
				return !(vault.Volume.Contains(point) && vault.Volume.Contains(target.position)) && vault.Volume.Crosses(point, target.position)
			}) {
			continue
		}
		if _, safe := w.layout.RevivalAtSpatial(target.position, space, w.worldObjects.active); safe {
			continue
		}
		delta := target.position.Sub(point)
		squared := int64(delta.X)*int64(delta.X) + int64(delta.Y)*int64(delta.Y) + int64(delta.Z)*int64(delta.Z)
		if closest == nil || squared < distance || squared == distance && target.body.Actor < closest.body.Actor {
			closest, distance = target, squared
		}
	}
	return closest
}
