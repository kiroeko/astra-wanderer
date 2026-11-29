//go:build amd64 && (windows || (linux && cgo))

package native

import (
	"cmp"
	"encoding/binary"
	"fmt"
	"slices"
	"sort"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/projectile"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	ExpeditionBow              = 8
	ExpeditionChargedBow       = 9
	expeditionBowBytes         = roundRevisionBytes + 8 // Revision followed by integer X/Z aim.
	ExpeditionProjectileEvent  = 40
	ExpeditionProjectileResult = 41
	ExpeditionChargeCanceled   = 42
	expeditionBowHitRadius     = 180
	expeditionBowAimLimit      = 2_000_000
)

type expeditionArrow struct {
	projectile.Flight
	seat           int
	revision       uint32
	sequence       uint64
	anchorTick     netcode.Tick
	anchorPosition projectile.Point
	charged        bool
}

type expeditionBowCooldown struct {
	owner netcode.ActorID
	until netcode.Tick
}

type expeditionCharge struct {
	owner       netcode.ActorID
	revision    uint32
	sequence    uint64
	releaseTick netcode.Tick
	velocity    projectile.Point
}

type expeditionProjectiles struct {
	skills           exploration.RangedSkills
	flights          []expeditionArrow
	cooldowns        []expeditionBowCooldown
	chargedCooldowns []expeditionBowCooldown
	charges          []expeditionCharge
	nextID           uint64
}

func newExpeditionProjectiles(seats int, skills exploration.RangedSkills) expeditionProjectiles {
	return expeditionProjectiles{skills: skills, cooldowns: make([]expeditionBowCooldown, seats),
		chargedCooldowns: make([]expeditionBowCooldown, seats), charges: make([]expeditionCharge, seats)}
}

func (p *expeditionProjectiles) clearSeat(seat int) {
	p.cooldowns[seat], p.chargedCooldowns[seat] = expeditionBowCooldown{}, expeditionBowCooldown{}
	p.charges[seat] = expeditionCharge{}
}

func (p *expeditionProjectiles) skill(charged bool) exploration.RangedSkill {
	if charged {
		return p.skills.Charged
	}
	return p.skills.Ordinary
}

// step uses positions after the native movement tick. An accepted launch starts
// moving on the next tick. Terrain queries never change chunk residency.
func (p *expeditionProjectiles) step(e *expedition, input netcode.TickInput, applied []bool) (
	changes []netcode.RegionChange, events []netcode.WorldEvent, damaged bool, err error,
) {
	grid := e.RecordGrid()
	bounds := projectileBounds(e.layout.Bounds)
	remaining := p.flights[:0]
	var targets expeditionArrowTargets
	if len(p.flights) != 0 {
		targets = newExpeditionArrowTargets(e)
	}
	for _, arrow := range p.flights {
		before := arrow.Position
		previousCell := grid.ChunkAt(arrow.Space, before.X, before.Z)
		result := projectile.Result{Path: projectile.Segment{From: before, To: before}, Stop: projectile.Expired}
		if e.players[arrow.seat] == arrow.Owner && e.revisions[arrow.seat] == arrow.revision {
			result = arrow.Advance(input.Tick, bounds, func(path projectile.Segment, add func(projectile.Collider)) {
				queryProjectileTerrain(e, arrow.Space, path, add)
				targets.visit(path, add)
			})
		}
		if result.Stop == projectile.Hit {
			index, found := targets.byActor[result.Target]
			if !found {
				return nil, nil, false, fmt.Errorf("expedition arrow %d resolved an unknown guard %d", arrow.ID, result.Target)
			}
			guard := &targets.guards[index]
			// A flight belongs to the admission revision. The growth bonus stays
			// fixed for that revision, including across checkpoint restoration.
			damage := min(1_000_000, p.skill(arrow.charged).Damage+e.rangedDamageBonus[arrow.seat])
			switch status := e.lib.damageExpeditionNPC(e.handle, bowOwnerCode(arrow.seat), guard.code, damage); {
			case status < 0:
				return nil, nil, false, fmt.Errorf("apply expedition arrow %d to guard %d: native status %d", arrow.ID, guard.code, status)
			case status == 0:
				damaged = true
				guard.health = max(0, guard.health-damage)
			default:
				result.Stop, result.Target = projectile.Expired, 0
			}
		}
		if result.Stop == projectile.Flying {
			nextCell := grid.ChunkAt(arrow.Space, arrow.Position.X, arrow.Position.Z)
			if nextCell != previousCell {
				arrow.anchorTick, arrow.anchorPosition = input.Tick, arrow.Position
				changes = append(changes, arrow.regionRecord())
			}
			remaining = append(remaining, arrow)
		} else {
			changes = append(changes, netcode.RegionChange{Record: arrow.regionKey(), Remove: true})
			events = append(events, arrow.resultEvent(result))
		}
		if notice, visible := arrow.observerEvent(e, grid, result); visible {
			events = append(events, notice)
		}
	}
	p.flights = remaining

	for seat, charge := range p.charges {
		if charge.owner == 0 {
			continue
		}
		if e.players[seat] != charge.owner || e.revisions[seat] != charge.revision || e.fighters[seat].health <= 0 {
			p.charges[seat] = expeditionCharge{}
			if e.players[seat] == charge.owner {
				events = append(events, charge.canceled())
			}
			continue
		}
		if input.Tick >= charge.releaseTick {
			p.charges[seat] = expeditionCharge{}
			changes = append(changes, p.launch(e, seat, charge.sequence, input.Tick, charge.velocity, true))
		}
	}

	for index, command := range input.Commands {
		if command.Kind != ExpeditionBow && command.Kind != ExpeditionChargedBow || len(command.Payload) != expeditionBowBytes {
			continue
		}
		seat := slices.Index(e.players, command.Actor)
		if command.Actor == 0 || seat < 0 || e.fighters[seat].health <= 0 ||
			binary.LittleEndian.Uint32(command.Payload) != e.revisions[seat] {
			continue
		}
		charged := command.Kind == ExpeditionChargedBow
		skill := p.skill(charged)
		cooldown := p.cooldowns[seat]
		if charged {
			if !e.chargedBow[seat] || p.charges[seat].owner != 0 {
				continue
			}
			cooldown = p.chargedCooldowns[seat]
		}
		if cooldown.owner == command.Actor && input.Tick < cooldown.until {
			continue
		}
		velocity, valid := expeditionBowVelocity(e.rate, skill.Speed, command.Payload[roundRevisionBytes:])
		if !valid {
			continue
		}
		if charged {
			p.charges[seat] = expeditionCharge{owner: command.Actor, revision: e.revisions[seat], sequence: command.Sequence,
				releaseTick: input.Tick + skill.ChargeTicks(e.rate), velocity: velocity}
		} else {
			changes = append(changes, p.launch(e, seat, command.Sequence, input.Tick, velocity, false))
		}
		applied[index] = true
	}
	return changes, events, damaged, nil
}

func (p *expeditionProjectiles) launch(e *expedition, seat int, sequence uint64, tick netcode.Tick, velocity projectile.Point, charged bool) netcode.RegionChange {
	p.nextID++
	fighter := e.fighters[seat]
	position := projectile.Point{X: fighter.x, Z: fighter.z}
	skill := p.skill(charged)
	owner := e.players[seat]
	arrow := expeditionArrow{
		Flight: projectile.Flight{ID: p.nextID, Owner: owner, Position: position, Velocity: velocity,
			ExpiresAt: tick + skill.LifetimeTicks(e.rate)},
		seat: seat, revision: e.revisions[seat], sequence: sequence,
		anchorTick: tick, anchorPosition: position, charged: charged,
	}
	p.flights = append(p.flights, arrow)
	cooldown := expeditionBowCooldown{owner: owner, until: tick + skill.CooldownTicks(e.rate)}
	if charged {
		p.chargedCooldowns[seat] = cooldown
	} else {
		p.cooldowns[seat] = cooldown
	}
	return arrow.regionRecord()
}

func (charge expeditionCharge) canceled() netcode.WorldEvent {
	command := netcode.Command{Actor: charge.owner, Sequence: charge.sequence}
	return netcode.WorldEvent{Kind: ExpeditionChargeCanceled, Origin: command.PredictionOrigin(0),
		Recipients: &netcode.EventRecipients{Only: []netcode.ActorID{charge.owner}}}
}

func expeditionBowVelocity(rate uint32, speed int32, packed []byte) (projectile.Point, bool) {
	if rate == 0 || len(packed) != expeditionBowBytes-roundRevisionBytes {
		return projectile.Point{}, false
	}
	x := int64(int32(binary.LittleEndian.Uint32(packed)))
	z := int64(int32(binary.LittleEndian.Uint32(packed[4:])))
	if x < -expeditionBowAimLimit || x > expeditionBowAimLimit || z < -expeditionBowAimLimit ||
		z > expeditionBowAimLimit || x == 0 && z == 0 {
		return projectile.Point{}, false
	}
	// Use a fixed-point norm for small integer vectors such as (1,1).
	const scale = 1 << 10
	length := int64(projectileIntegerSqrt(uint64(x*x+z*z) * scale * scale))
	step := int64(uint32(speed) / rate)
	return projectile.Point{X: int32(x * step * scale / length), Z: int32(z * step * scale / length)}, true
}

func projectileIntegerSqrt(n uint64) uint64 {
	// Restoring square root, two input bits at a time.
	var root uint64
	for bit := uint64(1) << 62; bit != 0; bit >>= 2 {
		if n < root+bit {
			root >>= 1
			continue
		}
		n -= root + bit
		root = (root >> 1) + bit
	}
	return root
}

func projectileBounds(rect exploration.Rect) projectile.Rect {
	return projectile.Rect{Min: projectile.Point{X: rect.Min.X, Z: rect.Min.Z}, Max: projectile.Point{X: rect.Max.X, Z: rect.Max.Z}}
}

func queryProjectileTerrain(e *expedition, space uint32, path projectile.Segment, add func(projectile.Collider)) {
	seen := make(map[uint32]struct{})
	projectile.VisitCells(e.RecordGrid(), space, path, func(cell netcode.ChunkID) bool {
		e.catalog.ForEachBlocker(exploration.CollisionTile{Cell: cell}, func(blocker exploration.CollisionBlocker) bool {
			if _, added := seen[blocker.ID]; !added && !blocker.IsOpen(e.worldObjects.active) {
				seen[blocker.ID] = struct{}{}
				add(projectile.Collider{Bounds: projectileBounds(blocker.Bounds)})
			}
			return true
		})
		return true
	})
}

type expeditionArrowTarget struct {
	projectile.Collider
	code   uint32
	health int32
}

type expeditionArrowTargets struct {
	guards  []expeditionArrowTarget
	byActor map[netcode.ActorID]int
}

func newExpeditionArrowTargets(e *expedition) expeditionArrowTargets {
	targets := expeditionArrowTargets{guards: make([]expeditionArrowTarget, 0, e.last.npcCount), byActor: make(map[netcode.ActorID]int)}
	for _, guard := range e.npcs[:e.last.npcCount] {
		if guard.fighter.health <= 0 {
			continue
		}
		x, z := guard.fighter.x, guard.fighter.z
		targets.guards = append(targets.guards, expeditionArrowTarget{
			Collider: projectile.Collider{
				Bounds: projectile.Rect{Min: projectile.Point{X: x - expeditionBowHitRadius, Z: z - expeditionBowHitRadius},
					Max: projectile.Point{X: x + expeditionBowHitRadius, Z: z + expeditionBowHitRadius}},
				Target: e.actorID(guard.code),
			},
			code: guard.code, health: guard.fighter.health,
		})
	}
	slices.SortFunc(targets.guards, func(a, b expeditionArrowTarget) int {
		return cmp.Or(cmp.Compare(a.Bounds.Min.X, b.Bounds.Min.X), cmp.Compare(a.Target, b.Target))
	})
	for index, guard := range targets.guards {
		targets.byActor[guard.Target] = index
	}
	return targets
}

func (targets expeditionArrowTargets) visit(path projectile.Segment, add func(projectile.Collider)) {
	minX, maxX := min(path.From.X, path.To.X), max(path.From.X, path.To.X)
	minZ, maxZ := min(path.From.Z, path.To.Z), max(path.From.Z, path.To.Z)
	// All guard hitboxes have the same radius, so sorting by Min.X also
	// orders Max.X. A hitbox straddling a grid edge is still a candidate.
	first := sort.Search(len(targets.guards), func(i int) bool { return targets.guards[i].Bounds.Max.X >= minX })
	for _, guard := range targets.guards[first:] {
		if guard.Bounds.Min.X > maxX {
			break
		}
		if guard.health > 0 && guard.Bounds.Min.Z <= maxZ && guard.Bounds.Max.Z >= minZ {
			add(guard.Collider)
		}
	}
}

func bowOwnerCode(seat int) uint32 {
	if seat == 0 {
		return 0
	}
	return uint32(seat + 1)
}

func (arrow expeditionArrow) regionKey() netcode.RoomRecord {
	return netcode.RoomRecord{Collection: exploration.ProjectileCollection, ID: strconv.FormatUint(arrow.ID, 10)}
}

func (arrow expeditionArrow) regionRecord() netcode.RegionChange {
	key := arrow.regionKey()
	payload := binary.LittleEndian.AppendUint64(make([]byte, 0, exploration.ProjectileRecordBytes), uint64(arrow.anchorTick))
	payload = binary.LittleEndian.AppendUint64(payload, uint64(arrow.ExpiresAt))
	payload = appendProjectilePoint(payload, arrow.anchorPosition)
	payload = appendProjectilePoint(payload, arrow.Velocity)
	payload = binary.LittleEndian.AppendUint32(payload, uint32(arrow.Owner))
	key.Data = binary.LittleEndian.AppendUint64(payload, arrow.sequence)
	return netcode.RegionChange{Record: key, X: arrow.anchorPosition.X, Z: arrow.anchorPosition.Z, Space: arrow.Space}
}

func (arrow expeditionArrow) observerEvent(e *expedition, grid netcode.RecordGrid, result projectile.Result) (netcode.WorldEvent, bool) {
	var seats []netcode.ActorID
	for seat, id := range e.players {
		if id == 0 {
			continue
		}
		fighter := e.fighters[seat]
		observer := netcode.ActorState{ID: id, X: fighter.x, Z: fighter.z}
		if result.Stop == projectile.Flying &&
			(grid.InView(observer, arrow.Space, result.Path.From.X, result.Path.From.Z) ||
				grid.InView(observer, arrow.Space, result.Path.To.X, result.Path.To.Z)) {
			continue // A regional baseline already describes the flight at either end.
		}
		if projectile.IntersectsView(grid, observer, arrow.Space, result.Path) {
			seats = append(seats, id)
		}
	}
	if len(seats) == 0 {
		return netcode.WorldEvent{}, false
	}
	payload := binary.LittleEndian.AppendUint64(make([]byte, 0, 25), arrow.ID)
	payload = appendProjectilePoint(payload, result.Path.From)
	payload = appendProjectilePoint(payload, result.Path.To)
	return netcode.WorldEvent{Kind: ExpeditionProjectileEvent, Payload: append(payload, byte(result.Stop)),
		Recipients: &netcode.EventRecipients{Only: seats}, Unreliable: result.Stop == projectile.Flying,
		AfterRecords: result.Stop != projectile.Flying}, true
}

func (arrow expeditionArrow) resultEvent(result projectile.Result) netcode.WorldEvent {
	payload := binary.LittleEndian.AppendUint64(make([]byte, 0, 13), arrow.ID)
	payload = binary.LittleEndian.AppendUint32(payload, uint32(result.Target))
	event := netcode.WorldEvent{Kind: ExpeditionProjectileResult, Payload: append(payload, byte(result.Stop)),
		Recipients: &netcode.EventRecipients{Only: []netcode.ActorID{arrow.Owner}}}
	if arrow.sequence != 0 {
		command := netcode.Command{Actor: arrow.Owner, Sequence: arrow.sequence}
		event.Origin = command.PredictionOrigin(0)
	}
	return event
}

func appendProjectilePoint(payload []byte, point projectile.Point) []byte {
	return binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(payload, uint32(point.X)), uint32(point.Z))
}
