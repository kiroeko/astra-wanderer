//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/binary"
	"errors"
	"slices"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/projectile"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const spatialProjectileCastBytes = 12

type spatialShot struct {
	Owner, Source netcode.ActorID
	Action        uint32
	Sequence      uint64
	Velocity      spatial.Point
	Damage        int32
	Element       combat.AttackElement
	Principal     string `json:",omitempty"`
}

type spatialFlight struct {
	spatialShot
	ID                          uint64
	Launch, Expires             netcode.Tick
	Origin, Position, Published spatial.Point
	Space                       uint32
}

func (w *spatialExpedition) canUseSpatialProjectile(action uint32, profile combat.PlayerProfile) bool {
	return w.layout.RangedSkills.Allows(action, profile.ProjectileActions)
}

func (w *spatialExpedition) spatialProjectileDamage(action uint32, profile combat.PlayerProfile, body *spatialFighter) int32 {
	return min(1_000_000, w.layout.RangedSkills[action].Damage+profile.RangedDamageBonus+profile.ActionDamageBonus(action)+
		combat.EffectiveModifiers(body.Buffs, w.state.Tick, w.wallTimeMS).Attack)
}

func (w *spatialExpedition) spatialSkillViews(body *spatialFighter, profile combat.PlayerProfile) []*combat.ProjectileSkillView {
	var views []*combat.ProjectileSkillView
	for _, action := range w.rangedActions {
		if !w.canUseSpatialProjectile(action, profile) {
			continue
		}
		views = append(views, &combat.ProjectileSkillView{Action: action, ReadyTick: uint64(body.Ready[action]),
			Damage: w.spatialProjectileDamage(action, profile, body)})
	}
	return views
}

func (w *spatialExpedition) castSpatialProjectile(command netcode.Command, seat *spatialSeat, index int, frame *netcode.Frame) bool {
	profile := seat.profile()
	if !w.canUseSpatialProjectile(command.Kind, profile) || len(command.Payload) < spatialProjectileCastBytes {
		return false
	}
	skill := w.layout.RangedSkills[command.Kind]
	rate := w.config.TicksPerSecond
	if _, valid := spatialProjectileVelocity(skill.Speed, rate, command.Payload[:spatialProjectileCastBytes]); !valid {
		return false
	}
	body := seat.fighter()
	aim, tier, release, applied := w.spatialChargeInput(command, body, spatialProjectileCastBytes)
	if !release {
		return applied
	}
	if len(w.state.Flights) >= w.spatialFlightBudget() || !w.actionReady(command, seat, index, frame) {
		return false
	}
	velocity, _ := spatialProjectileVelocity(skill.Speed, rate, aim)
	wait, damage := chargedTiming(skill.Hold, tier, skill.CooldownMS, w.spatialProjectileDamage(command.Kind, profile, body))
	shot := spatialShot{Owner: command.Actor, Source: body.Actor, Action: command.Kind, Sequence: command.Sequence,
		Velocity: velocity, Damage: damage, Element: profile.Element, Principal: seat.CampaignPrincipal}
	body.setReady(command.Kind, w.state.Tick+combat.ChargeTicks(wait, rate))
	w.launchSpatialProjectile(shot, seat.Position, seat.Space, skill.LifetimeTicks(rate, tier > 0), frame)
	w.applySpatialSkillEffect(body, command.Kind)
	return true
}

func (w *spatialExpedition) keepsCombatWork() bool {
	return w.state.Dungeon == nil && (len(w.state.Flights) != 0 || len(w.state.Strikes) != 0)
}

func (w *spatialExpedition) spatialFlightBudget() int {
	return w.layout.ProjectileCapacity(SpatialExpeditionBodies(w.config.MaxPlayers, w.layout))
}

func spatialProjectileVelocity(speed int32, rate uint32, payload []byte) (spatial.Point, bool) {
	x := int64(int32(binary.LittleEndian.Uint32(payload)))
	y := int64(int32(binary.LittleEndian.Uint32(payload[4:])))
	z := int64(int32(binary.LittleEndian.Uint32(payload[8:])))
	if x < -projectileAimLimit || x > projectileAimLimit || y < -projectileAimLimit || y > projectileAimLimit ||
		z < -projectileAimLimit || z > projectileAimLimit || x == 0 && y == 0 && z == 0 {
		return spatial.Point{}, false
	}
	const scale = 1 << 10
	length := int64(projectileIntegerSqrt(uint64(x*x+y*y+z*z) * scale * scale))
	step := int64(speed) * scale / int64(rate)
	return spatial.Point{X: int32(x * step / length), Y: int32(y * step / length), Z: int32(z * step / length)}, true
}

func (w *spatialExpedition) launchSpatialProjectile(shot spatialShot, feet spatial.Point, space uint32, life netcode.Tick, frame *netcode.Frame) {
	w.state.NextShot++
	origin := feet.Add(spatial.Point{Y: w.mapDef.Body.Height / 2})
	if w.spaceAt(origin) != space {
		origin = feet
	}
	flight := spatialFlight{spatialShot: shot, ID: w.state.NextShot, Space: space,
		Launch: w.state.Tick, Expires: w.state.Tick + life,
		Origin: origin, Position: origin, Published: origin}
	w.state.Flights = append(w.state.Flights, flight)
	frame.RegionChanges = append(frame.RegionChanges, flight.region())
}

func (f spatialFlight) record() netcode.RoomRecord {
	return netcode.RoomRecord{Collection: spatial.ProjectileCollection, ID: strconv.FormatUint(f.ID, 10)}
}

func (f spatialFlight) region() netcode.RegionChange {
	record := f.record()
	payload := binary.LittleEndian.AppendUint64(make([]byte, 0, spatial.ProjectileRecordBytes), uint64(f.Launch))
	payload = binary.LittleEndian.AppendUint64(payload, uint64(f.Expires))
	payload = spatial.AppendPoint(payload, f.Origin)
	payload = spatial.AppendPoint(payload, f.Velocity)
	payload = binary.LittleEndian.AppendUint32(payload, uint32(f.Owner))
	payload = binary.LittleEndian.AppendUint32(payload, uint32(f.Source))
	payload = binary.LittleEndian.AppendUint64(payload, f.Sequence)
	record.Data = binary.LittleEndian.AppendUint32(payload, f.Action)
	return netcode.RegionChange{Record: record, X: f.Published.X, Z: f.Published.Z, Space: f.Space}
}

func (w *spatialExpedition) advanceSpatialProjectiles(tick netcode.Tick, frame *netcode.Frame, fighting bool) {
	grid := w.RecordGrid()
	flights := w.state.Flights[:0]
	for _, flight := range w.state.Flights {
		from := flight.Position
		to, stop, actor := from, projectile.Expired, netcode.ActorID(0)
		if fighting && tick <= flight.Expires {
			to, stop, actor = w.sweepSpatialFlight(flight)
		}
		if stop == projectile.Flying && tick == flight.Expires {
			stop = projectile.Expired
		}
		if stop != projectile.Flying {
			frame.RegionChanges = append(frame.RegionChanges, netcode.RegionChange{Record: flight.record(), Remove: true})
			w.spatialProjectileImpact(flight, to, stop, actor, frame)
			continue
		}
		flight.Position = to
		if grid.ChunkAt(flight.Space, from.X, from.Z) != grid.ChunkAt(flight.Space, to.X, to.Z) {
			flight.Published = to
			frame.RegionChanges = append(frame.RegionChanges, flight.region())
		}
		flights = append(flights, flight)
	}
	w.state.Flights = flights
}

func (w *spatialExpedition) sweepSpatialFlight(flight spatialFlight) (spatial.Point, projectile.StopReason, netcode.ActorID) {
	from, to := flight.Position, flight.Position.Add(flight.Velocity)
	bounds := spatial.Between(from, to)
	at, stop, target := 1.0, projectile.Flying, netcode.ActorID(0)
	block := func(entry float64) {
		if entry <= at {
			at, stop, target = entry, projectile.Blocked, 0
		}
	}
	if !w.mapDef.Bounds.Contains(to) {
		_, edge, _ := w.mapDef.Bounds.SegmentInterval(from, to)
		block(edge)
	}
	w.scratch = w.projectileBlockers.query(bounds, w.scratch)
	for _, id := range w.scratch {
		if entry, _, hit := w.mapDef.ProjectileBlockers[id].SegmentInterval(from, to); hit {
			block(entry)
		}
	}
	w.doorScratch = w.doors.query(bounds, w.doorScratch)
	for _, id := range w.doorScratch {
		object := w.doorValues[id]
		if !w.worldObjects.active[object.Key] {
			if entry, _, hit := object.OpensVolume.SegmentInterval(from, to); hit {
				block(entry)
			}
		}
	}
	w.scratch = w.vaults.query(bounds, w.scratch)
	for _, id := range w.scratch {
		box := w.mapDef.Vaults[id].Volume
		blockProjectileBoundary(box, from, to, block)
	}
	w.scratch = w.areas.query(bounds, w.scratch)
	for _, id := range w.scratch {
		box := w.mapDef.Simulation.Areas[id].Bounds
		// Simulation spaces include the minimum face and exclude the maximum.
		box.Max = box.Max.Sub(spatial.Point{X: 1, Y: 1, Z: 1})
		blockProjectileBoundary(box, from, to, block)
	}
	w.scratch = w.targets.query(bounds, w.scratch)
	for _, id := range w.scratch {
		if _, active := w.active[id]; !active || w.regionSpaces[w.guardRegion[id]] != flight.Space ||
			w.health(id) == 0 {
			continue
		}
		entry, hit := w.mapDef.Body.SegmentEntry(w.guardPosition(id), from, to)
		actor := spatialGuardBase + netcode.ActorID(id)
		if hit && (entry < at || entry == at && stop != projectile.Blocked && (target == 0 || actor < target)) {
			at, stop, target = entry, projectile.Hit, actor
		}
	}
	interpolate := func(a, b int32) int32 { return a + int32(float64(b-a)*at) }
	return spatial.Point{X: interpolate(from.X, to.X), Y: interpolate(from.Y, to.Y), Z: interpolate(from.Z, to.Z)}, stop, target
}

func blockProjectileBoundary(box spatial.Box, from, to spatial.Point, block func(float64)) {
	if box.Contains(from) && box.Contains(to) {
		return
	}
	if entry, exit, hit := box.SegmentInterval(from, to); hit {
		if box.Contains(from) {
			block(exit)
		} else {
			block(entry)
		}
	}
}

func (w *spatialExpedition) spatialProjectileImpact(flight spatialFlight, to spatial.Point, stop projectile.StopReason,
	target netcode.ActorID, frame *netcode.Frame) {
	value := int32(0)
	owner := flight.Owner
	if joined := w.state.Seats[owner]; joined == nil || joined.CampaignPrincipal != flight.Principal {
		owner = 0
	}
	if stop == projectile.Hit {
		id := uint32(target - spatialGuardBase)
		before := len(frame.Events)
		value = w.hitSpatialGuard(id, owner, flight.Source, flight.Damage, &frame.Events)
		if owner == 0 {
			for i := before; i < len(frame.Events); i++ {
				if frame.Events[i].Kind == ArenaDefeatedEvent {
					exploration.AttachDetachedFinisher(&frame.Events[i], flight.Principal)
				}
			}
		}
	}
	recipients := make([]netcode.ActorID, 0, len(w.state.Seats))
	for id, seat := range w.state.Seats {
		if id == owner || seat.Space == flight.Space && w.mapDef.Network.Includes(seat.Position, to) {
			recipients = append(recipients, id)
		}
	}
	slices.Sort(recipients)
	if len(recipients) == 0 {
		return
	}
	payload := binary.LittleEndian.AppendUint64(nil, flight.ID)
	payload = spatial.AppendPoint(payload, to)
	payload = binary.LittleEndian.AppendUint32(payload, uint32(flight.Source))
	payload = binary.LittleEndian.AppendUint32(payload, uint32(target))
	event := netcode.WorldEvent{Kind: spatial.ProjectileImpactEvent, Value: value,
		Payload: append(payload, byte(stop), byte(flight.Element)), AfterRecords: true, Recipients: &netcode.EventRecipients{Only: recipients}}
	if flight.Sequence != 0 && owner != 0 {
		event.Origin = (netcode.Command{Actor: owner, Sequence: flight.Sequence}).PredictionOrigin(0)
	}
	frame.Events = append(frame.Events, event)
}

func (w *spatialExpedition) validateSpatialProjectiles(state spatialState) error {
	if len(state.Flights) > w.spatialFlightBudget() {
		return errors.New("too many spatial projectiles in checkpoint")
	}
	valid := func(shot spatialShot) bool {
		skill, exists := w.layout.RangedSkills[shot.Action]
		return exists && shot.Owner > 0 && shot.Owner < firstFormationActor && shot.Source != 0 && shot.Source < spatialGuardBase &&
			shot.Element.Valid() && (shot.Principal == "" || keys.Valid(shot.Principal, 64)) &&
			shot.Damage > 0 && shot.Damage <= 1_000_000 &&
			shot.Velocity != (spatial.Point{}) && shot.Velocity.Near(spatial.Point{}, skill.Speed/int32(w.config.TicksPerSecond)+2)
	}
	var last uint64
	for _, flight := range state.Flights {
		if !valid(flight.spatialShot) || flight.ID <= last || flight.ID > state.NextShot || flight.Launch > state.Tick ||
			flight.Expires <= state.Tick || !w.layout.RangedSkills[flight.Action].HasLifetime(flight.Expires-flight.Launch, w.config.TicksPerSecond) ||
			!w.mapDef.Bounds.Contains(flight.Origin) || !w.mapDef.Bounds.Contains(flight.Position) ||
			!w.mapDef.Bounds.Contains(flight.Published) || flight.Space > uint32(len(w.mapDef.Simulation.Areas)) {
			return errors.New("invalid spatial flight checkpoint")
		}
		last = flight.ID
	}
	for _, seat := range state.Seats {
		check := func(fighter spatialFighter, profile combat.PlayerProfile) bool {
			for action, ready := range fighter.Ready {
				_, melee := w.attacks[action]
				if !melee && !w.canUseSpatialProjectile(action, profile) ||
					ready == 0 || ready > state.Tick+660*netcode.Tick(w.config.TicksPerSecond) {
					return false
				}
			}
			return true
		}
		if seat.Formation == nil {
			if !check(seat.DefaultFighter, seat.DefaultProfile) {
				return errors.New("invalid spatial fighter cooldowns")
			}
			continue
		}
		for _, body := range seat.Formation.Bodies {
			if !check(body.spatialFighter, body.Profile) {
				return errors.New("invalid spatial formation cooldowns")
			}
		}
		for _, body := range seat.Formation.Benched {
			if !check(body.spatialFighter, body.Profile) {
				return errors.New("invalid benched spatial fighter cooldowns")
			}
		}
	}
	return nil
}
