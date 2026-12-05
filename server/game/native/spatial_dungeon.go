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
		case combat.CharacterEffectSignal:
			results[i] = w.spatialCharacterEffect(signal.Payload)
		case combat.ChargeResistanceSignal:
			results[i].Rejected = !w.updateChargeResistance(signal.Payload)
		case combat.ActivitySignal:
			results[i] = w.updateSpatialActivity(signal.Payload)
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
		case exploration.BossRespawnSignal:
			ordinal, defeat, valid := w.layout.DecodeBossRespawn(signal.Payload)
			results[i].Rejected = !valid
			if valid {
				guard := ordinal - 1
				if w.state.GuardCooldowns[guard] != 0 && w.state.BossDefeats[guard] == defeat {
					w.state.GuardCooldowns[guard] = input.Tick
					w.refreshSpatialGuard(guard)
				}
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
	clear(w.state.GuardFocus)
	clear(w.state.GuardEngaged)
	clear(w.warmActors)
	clear(w.active)
}

type spatialGuardTarget struct {
	body        *spatialFighter
	position    spatial.Point
	space       uint32
	accountSeat netcode.ActorID
	withdrawing bool
}

func (w *spatialExpedition) spatialExplorationThreat(id netcode.ActorID, seat *spatialSeat) (threatened, boss bool) {
	if w.state.Dungeon != nil || w.layout.Home {
		return false, false
	}
	threatened = w.guardThreatens(id)
	for guard := range w.active {
		if w.health(guard) > 0 && w.layout.IsWorldBoss(spatialGuardBase+netcode.ActorID(guard)) {
			target := spatialGuardTarget{body: seat.fighter(), position: seat.Position, space: seat.Space, accountSeat: id}
			boss = boss || w.state.GuardFocus[guard].Seat == id || w.guardCanFocus(guard, target, w.guardAggro[guard].Radius, false)
		}
	}
	return threatened, boss
}

func (w *spatialExpedition) strikeSpatialGuards(frame *netcode.Frame) {
	if len(w.state.GuardFocus) == 0 {
		return
	}
	targets := make(map[netcode.ActorID]spatialGuardTarget)
	for _, target := range w.spatialGuardTargets() {
		targets[target.body.Actor] = target
	}
	for _, id := range slices.Sorted(maps.Keys(w.state.GuardFocus)) {
		tuning := w.guardCombat[id]
		if w.health(id) == 0 || w.state.GuardReady[id] > w.state.Tick {
			continue
		}
		target, found := targets[w.state.GuardFocus[id].Body]
		point := w.guardPosition(id)
		hitbox := spatial.Between(point, point.Add(spatial.Point{Y: w.mapDef.Body.Height})).Expand(tuning.Range, 0, tuning.Range)
		if !found || target.body.Health <= 0 || !w.lib.cylinderOverlaps(target.position, w.mapDef.Body, hitbox) ||
			!w.guardLineClear(point, target.position) {
			continue
		}
		w.lockSpatialGuardEncounter(id)
		power := tuning.Damage
		if encounter, locked := w.state.GuardEncounters[id]; locked {
			power = encounter.Damage
		}
		damage := min(target.body.Health, max(0, power-combat.EffectiveModifiers(target.body.Buffs, w.state.Tick, w.wallTimeMS).Defense))
		target.body.Health -= damage
		w.state.GuardReady[id] = w.state.Tick + w.residencyTicks(tuning.CooldownMS)
		frame.Events = append(frame.Events, netcode.WorldEvent{Kind: ArenaHitEvent, Source: spatialGuardBase + netcode.ActorID(id),
			Target: target.body.Actor, Value: damage})
		if damage > 0 {
			w.interruptSpatialCharges(target.accountSeat, target.body, false, frame)
		}
	}
}
