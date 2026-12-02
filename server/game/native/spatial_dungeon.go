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

type spatialGuardCombat struct {
	Damage, Range int32
}

func spatialDungeonGuard(rule *exploration.DungeonScenario, profile combat.FighterAttributes, guard *spatial.Guard) spatialGuardCombat {
	tuning := spatialGuardCombat{Damage: 8, Range: 900}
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
		case combat.ActivitySignal:
			results[i].Rejected = !w.updateSpatialActivity(signal.Payload)
		case exploration.WorldRankSignal:
			rank, valid := exploration.DecodeWorldRank(signal.Payload)
			if !w.layout.UsesWorldRank() || !valid {
				results[i].Rejected = true
			} else if rank.Revision > w.state.WorldRank.Revision {
				w.state.WorldRank = rank
			}
		case combat.DungeonInteractSignal:
			results[i].Rejected = !w.spatialDungeonInteraction(signal.Payload, input.Players)
		case combat.ReviveInPlaceSignal:
			results[i].Rejected = !w.reviveSpatialFormation(signal.Payload)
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
	return w.state.Dungeon.interact(w.layout.Dungeon, use, seat.fighter().Actor, func(point spatial.Point, radius int32) bool {
		return w.mapDef.CanInteract(seat.Position, point, seat.Space, radius)
	})
}

func (w *spatialExpedition) advanceDungeon(input netcode.TickInput, frame *netcode.Frame) error {
	state := w.state.Dungeon
	if state == nil {
		return nil
	}
	var alive []netcode.ActorID
	if state.Phase == combat.DungeonFighting {
		w.strikeSpatialDungeonGuards(frame)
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
	position spatial.Point
	space    uint32
}

func (w *spatialExpedition) strikeSpatialDungeonGuards(frame *netcode.Frame) {
	if len(w.active) == 0 {
		return
	}
	var targets []spatialGuardTarget
	for _, seat := range w.state.Seats {
		if active := seat.fighter(); active.Health > 0 {
			targets = append(targets, spatialGuardTarget{active, seat.Position, seat.Space})
		}
		if seat.Formation != nil {
			for i := range seat.Formation.Bodies {
				body := &seat.Formation.Bodies[i]
				if body.WithdrawUntil != 0 && body.Health > 0 {
					targets = append(targets, spatialGuardTarget{&body.spatialFighter, body.LastPosition, body.LastSpace})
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
		damage := min(closest.Health, tuning.Damage)
		closest.Health -= damage
		w.state.GuardReady[id] = w.state.Tick + netcode.Tick(w.config.TicksPerSecond)
		frame.Events = append(frame.Events, netcode.WorldEvent{Kind: ArenaHitEvent, Source: spatialGuardBase + netcode.ActorID(id),
			Target: closest.Actor, Value: damage})
	}
}

func closestSpatialGuardTarget(w *spatialExpedition, targets []spatialGuardTarget, point spatial.Point, hitbox spatial.Box,
	space uint32) *spatialFighter {
	var closest *spatialFighter
	var distance int64
	for _, target := range targets {
		if target.body.Health == 0 || target.space != space || !w.lib.cylinderOverlaps(target.position, w.mapDef.Body, hitbox) ||
			slices.ContainsFunc(w.mapDef.Vaults, func(vault spatial.Vault) bool {
				return !(vault.Volume.Contains(point) && vault.Volume.Contains(target.position)) && vault.Volume.Crosses(point, target.position)
			}) {
			continue
		}
		delta := target.position.Sub(point)
		squared := int64(delta.X)*int64(delta.X) + int64(delta.Y)*int64(delta.Y) + int64(delta.Z)*int64(delta.Z)
		if closest == nil || squared < distance || squared == distance && target.body.Actor < closest.Actor {
			closest, distance = target.body, squared
		}
	}
	return closest
}
