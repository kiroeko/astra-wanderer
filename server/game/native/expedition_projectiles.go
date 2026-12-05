//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"cmp"
	"encoding/binary"
	"fmt"
	"maps"
	"slices"
	"sort"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/projectile"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	ExpeditionBow              = exploration.OrdinaryArrowAction
	ExpeditionChargedBow       = exploration.ChargedArrowAction
	projectileCastBytes        = roundRevisionBytes + 8 // Revision followed by integer X/Z aim.
	ExpeditionProjectileEvent  = 40
	ExpeditionProjectileResult = 41
	expeditionProjectileRadius = 180
	projectileAimLimit         = 2_000_000
	// Native combat applies the damage. The world still owns the cast identity.
	expeditionProjectileSource = ^uint32(0)
)

type expeditionProjectile struct {
	projectile.Flight
	ownerSeat netcode.ActorID
	principal string
	damage    int32
	element   combat.AttackElement
	sequence  uint64
	basisTick netcode.Tick
	origin    projectile.Point
	published projectile.Point
	action    uint32
}

type projectileSkillState struct {
	ready  netcode.Tick
	charge combat.ChargeState
}

type expeditionProjectiles struct {
	skills  exploration.RangedSkills
	actions []uint32
	flights []expeditionProjectile
	impacts []expeditionProjectile
	states  map[uint32][]projectileSkillState
	nextID  uint64
}

func newExpeditionProjectiles(seats int, skills exploration.RangedSkills) expeditionProjectiles {
	p := expeditionProjectiles{skills: skills, actions: slices.Sorted(maps.Keys(skills)), states: make(map[uint32][]projectileSkillState, len(skills))}
	for _, action := range p.actions {
		p.states[action] = make([]projectileSkillState, seats)
	}
	return p
}

func (p *expeditionProjectiles) clearSeat(seat int) {
	for _, states := range p.states {
		states[seat] = projectileSkillState{}
	}
}

func (p *expeditionProjectiles) canUse(action uint32, grants []uint32) bool {
	return p.skills.Allows(action, grants)
}

func (e *expedition) projectileDamage(seat int, action uint32) int32 {
	return min(1_000_000, e.projectiles.skills[action].Damage+e.rangedDamageBonus[seat]+e.projectileDamageBonuses[seat][action]+e.commands[seat].attackBonus)
}

// step uses positions after the native movement tick. An accepted launch starts
// moving on the next tick. Terrain queries never change chunk residency.
func (p *expeditionProjectiles) step(e *expedition, input netcode.TickInput, applied []bool, deferred *[]netcode.Tick) (
	changes []netcode.RegionChange, events []netcode.WorldEvent, damaged bool, err error,
) {
	grid := e.RecordGrid()
	bounds := projectileBounds(e.layout.Bounds)
	remaining := p.flights[:0]
	p.impacts = p.impacts[:0]
	var targets expeditionProjectileTargets
	if len(p.flights) != 0 {
		targets = newExpeditionProjectileTargets(e)
	}
	for _, arrow := range p.flights {
		before := arrow.Position
		previousCell := grid.ChunkAt(arrow.Space, before.X, before.Z)
		result := arrow.Advance(input.Tick, bounds, func(path projectile.Segment, add func(projectile.Collider)) {
			queryProjectileTerrain(e, arrow.Space, path, add)
			targets.visit(path, add)
		})
		if result.Stop == projectile.Hit {
			index, found := targets.byActor[result.Target]
			if !found {
				return nil, nil, false, fmt.Errorf("expedition projectile %d resolved an unknown guard %d", arrow.ID, result.Target)
			}
			guard := &targets.guards[index]
			switch health := e.lib.damageExpeditionNPC(e.handle, expeditionProjectileSource, guard.code, arrow.damage); {
			case health >= 0:
				damaged = true
				guard.health = health
				p.impacts = append(p.impacts, arrow)
			case health == -2:
				result.Stop, result.Target = projectile.Expired, 0
			default:
				return nil, nil, false, fmt.Errorf("apply expedition projectile %d to guard %d: native status %d", arrow.ID, guard.code, health)
			}
		}
		if result.Stop == projectile.Flying {
			nextCell := grid.ChunkAt(arrow.Space, arrow.Position.X, arrow.Position.Z)
			if nextCell != previousCell {
				arrow.published = arrow.Position
				changes = append(changes, arrow.regionRecord())
			}
			remaining = append(remaining, arrow)
		} else {
			changes = append(changes, netcode.RegionChange{Record: projectile.RecordKey(arrow.ID), Remove: true})
			if e.projectileOwnerPresent(arrow) {
				notice := arrow.resultEvent(result)
				notice.Recipients.Only[0] = arrow.ownerSeat
				if notice.Origin != nil {
					notice.Origin.Actor = arrow.ownerSeat
				}
				events = append(events, notice)
			}
		}
		if notice, visible := arrow.observerEvent(e, grid, result); visible {
			events = append(events, notice)
		}
	}
	p.flights = remaining

	for index, command := range input.Commands {
		skill, found := p.skills[command.Kind]
		if !found || len(command.Payload) != projectileCastBytes && (skill.Hold == nil || len(command.Payload) != projectileCastBytes+1) {
			continue
		}
		seat := slices.Index(e.players, command.Actor)
		if command.Actor == 0 || seat < 0 || e.fighters[seat].health <= 0 ||
			binary.LittleEndian.Uint32(command.Payload) != e.revisions[seat] ||
			!p.canUse(command.Kind, e.projectileGrants[seat]) {
			continue
		}
		aim := command.Payload[roundRevisionBytes:projectileCastBytes]
		velocity, valid := expeditionProjectileVelocity(e.rate, skill.Speed, aim)
		if !valid {
			continue
		}
		state := &p.states[command.Kind][seat]
		tier := 0
		if len(command.Payload) == projectileCastBytes+1 {
			phase := command.Payload[projectileCastBytes]
			if phase == combat.ChargePress && input.Tick < state.ready {
				continue
			}
			var accepted bool
			tier, accepted = state.charge.Input(skill.Hold, input.Tick, e.rate, command.Sequence, phase, aim)
			if !accepted {
				continue
			}
			if phase != combat.ChargeRelease {
				applied[index] = true
				continue
			}
			velocity, _ = expeditionProjectileVelocity(e.rate, skill.Speed, state.charge.Aim[:8])
			state.charge = combat.ChargeState{}
		} else if state.charge.Started != 0 {
			continue
		}
		if input.Tick < state.ready {
			if len(command.Payload) == projectileCastBytes && command.CanDefer(input.Tick, state.ready) {
				deferCombatCommand(deferred, len(input.Commands), index, state.ready)
			}
			continue
		}
		if len(p.flights) >= e.layout.ProjectileCapacity(len(e.players)) {
			continue
		}
		wait, damage := chargedTiming(skill.Hold, tier, skill.CooldownMS, e.projectileDamage(seat, command.Kind))
		changes = append(changes, p.launch(e, seat, command.Sequence, input.Tick, velocity, command.Kind, damage, tier > 0))
		state.ready = input.Tick + combat.ChargeTicks(wait, e.rate)
		applied[index] = true
	}
	return changes, events, damaged, nil
}

func (p *expeditionProjectiles) launch(e *expedition, seat int, sequence uint64, tick netcode.Tick, velocity projectile.Point, action uint32,
	damage int32, held bool,
) netcode.RegionChange {
	p.nextID++
	fighter := e.fighters[seat]
	position := projectile.Point{X: fighter.x, Z: fighter.z}
	skill := p.skills[action]
	owner := e.players[seat]
	ownerSeat := e.rewardSeats[owner]
	if ownerSeat == 0 {
		ownerSeat = owner
	}
	arrow := expeditionProjectile{
		Flight: projectile.Flight{ID: p.nextID, Owner: owner, Position: position, Velocity: velocity,
			ExpiresAt: tick + skill.LifetimeTicks(e.rate, held)},
		ownerSeat: ownerSeat, principal: e.projectilePrincipals[ownerSeat], damage: damage,
		element: e.elements[seat], sequence: sequence,
		basisTick: tick, origin: position, published: position, action: action,
	}
	p.flights = append(p.flights, arrow)
	return arrow.regionRecord()
}

func (e *expedition) projectileOwnerPresent(shot expeditionProjectile) bool {
	if principal, joined := e.projectilePrincipals[shot.ownerSeat]; joined {
		return principal == shot.principal
	}
	return shot.principal == "" && shot.Owner == shot.ownerSeat && slices.Contains(e.players, shot.Owner)
}

func (e *expedition) cancelPlanarCharges(index int, force bool, events *[]netcode.WorldEvent) {
	body := e.players[index]
	for _, action := range e.projectiles.actions {
		state := &e.projectiles.states[action][index]
		hold := state.charge
		if hold.Started != 0 && (force || hold.Interrupted(e.projectiles.skills[action].Hold, e.tick, e.rate, e.fighters[index].health, false)) {
			state.charge = combat.ChargeState{}
			*events = append(*events, hold.Canceled(body, body, action))
		}
	}
}

func (e *expedition) planarChargeMovement(seat int) uint32 {
	move := uint32(100)
	for _, action := range e.projectiles.actions {
		rules, state := e.projectiles.skills[action].Hold, e.projectiles.states[action][seat]
		if state.charge.Started != 0 {
			if tier, _ := state.charge.Tier(rules, e.tick, e.rate); tier != 0 {
				move = min(move, rules.Movement())
			}
		}
	}
	return move
}

func expeditionProjectileVelocity(rate uint32, speed int32, packed []byte) (projectile.Point, bool) {
	if rate == 0 || len(packed) != projectileCastBytes-roundRevisionBytes {
		return projectile.Point{}, false
	}
	x := int64(int32(binary.LittleEndian.Uint32(packed)))
	z := int64(int32(binary.LittleEndian.Uint32(packed[4:])))
	if x < -projectileAimLimit || x > projectileAimLimit || z < -projectileAimLimit ||
		z > projectileAimLimit || x == 0 && z == 0 {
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

type expeditionProjectileTarget struct {
	projectile.Collider
	code   uint32
	health int32
}

type expeditionProjectileTargets struct {
	guards  []expeditionProjectileTarget
	byActor map[netcode.ActorID]int
}

func newExpeditionProjectileTargets(e *expedition) expeditionProjectileTargets {
	targets := expeditionProjectileTargets{guards: make([]expeditionProjectileTarget, 0, e.last.npcCount), byActor: make(map[netcode.ActorID]int)}
	for _, guard := range e.npcs[:e.last.npcCount] {
		if guard.fighter.health <= 0 {
			continue
		}
		x, z := guard.fighter.x, guard.fighter.z
		targets.guards = append(targets.guards, expeditionProjectileTarget{
			Collider: projectile.Collider{
				Bounds: projectile.Rect{Min: projectile.Point{X: x - expeditionProjectileRadius, Z: z - expeditionProjectileRadius},
					Max: projectile.Point{X: x + expeditionProjectileRadius, Z: z + expeditionProjectileRadius}},
				Target: e.actorID(guard.code),
			},
			code: guard.code, health: guard.fighter.health,
		})
	}
	slices.SortFunc(targets.guards, func(a, b expeditionProjectileTarget) int {
		return cmp.Or(cmp.Compare(a.Bounds.Min.X, b.Bounds.Min.X), cmp.Compare(a.Target, b.Target))
	})
	for index, guard := range targets.guards {
		targets.byActor[guard.Target] = index
	}
	return targets
}

func (targets expeditionProjectileTargets) visit(path projectile.Segment, add func(projectile.Collider)) {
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

func expeditionOwnerCode(seat int) uint32 {
	if seat == 0 {
		return 0
	}
	return uint32(seat + 1)
}

func (shot expeditionProjectile) regionRecord() netcode.RegionChange {
	return shot.Flight.Region(shot.basisTick, shot.origin, shot.published, shot.sequence, shot.action)
}

func (arrow expeditionProjectile) observerEvent(e *expedition, grid netcode.RecordGrid, result projectile.Result) (netcode.WorldEvent, bool) {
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
	payload = projectile.AppendPoint(payload, result.Path.From)
	payload = projectile.AppendPoint(payload, result.Path.To)
	return netcode.WorldEvent{Kind: ExpeditionProjectileEvent, Payload: append(payload, byte(result.Stop)),
		Recipients: &netcode.EventRecipients{Only: seats}, Unreliable: result.Stop == projectile.Flying,
		AfterRecords: result.Stop != projectile.Flying}, true
}

func (arrow expeditionProjectile) resultEvent(result projectile.Result) netcode.WorldEvent {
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
