//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"cmp"
	"encoding/binary"
	"fmt"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type expeditionResidency struct {
	watched          map[netcode.ChunkID]struct{}
	visible          map[netcode.ChunkID]struct{}
	simulated        map[netcode.ChunkID]struct{}
	pendingGuards    map[netcode.ChunkID]guardDemand
	pendingPortals   map[netcode.ChunkID]int
	publishedPortals map[netcode.ChunkID]int
	parked           map[netcode.ChunkID]map[uint32]exploration.Point
	displaced        map[uint32]netcode.ChunkID
	demand           exploration.CollisionDemandSet
	// Loaded tile data is room-local; the source catalog is shared by every copy of the map.
	loaded map[exploration.CollisionTile][]exploration.CollisionBlocker
	status expeditionResidencyStats
}

type expeditionResidencyStats struct {
	SimulatedCells, CollisionTiles, DormantPositions int
	ActiveGuards                                     int
}

type guardDemand uint8

const (
	criticalGuard guardDemand = 1 << iota
	ordinaryGuard
)

type expeditionGuardCandidate struct {
	id   uint32
	cell netcode.ChunkID
	kind guardDemand
}

func (r *expeditionResidency) update(e *expedition, input netcode.TickInput) ([]netcode.RegionChange, error) {
	mechanisms, doorsChanged, err := e.worldObjects.applyState(e.layout, e.catalog, input.WorldState)
	if err != nil {
		return nil, err
	}
	if r.parked == nil {
		if r.watched == nil {
			r.watched = make(map[netcode.ChunkID]struct{})
		}
		r.parked = make(map[netcode.ChunkID]map[uint32]exploration.Point)
		r.displaced = make(map[uint32]netcode.ChunkID)
		r.loaded = make(map[exploration.CollisionTile][]exploration.CollisionBlocker)
		r.pendingGuards = make(map[netcode.ChunkID]guardDemand)
		if r.pendingPortals == nil {
			r.pendingPortals = make(map[netcode.ChunkID]int)
			r.publishedPortals = make(map[netcode.ChunkID]int)
		}
	}
	for _, change := range input.ChunkChanges {
		if change.Awake {
			r.watched[change.Cell] = struct{}{}
		} else {
			delete(r.watched, change.Cell)
		}
	}
	grid := e.RecordGrid()
	visible := maps.Clone(r.watched)
	demands := make([]exploration.CollisionDemand, 0, 1+len(input.Players)+int(e.last.npcCount))
	// A seat's first baseline is built in the same tick as its spawn.
	// The room's observer counts cover it on following ticks.
	planned := e.plannedSeats
	if len(input.Seats) != 0 {
		copy(planned, e.players)
	}
	for _, seat := range input.Seats {
		if !seat.Join {
			if index := slices.Index(planned, seat.Actor); index >= 0 {
				planned[index] = 0
			}
			continue
		}
		index := slices.Index(planned, 0)
		if index < 0 {
			return nil, fmt.Errorf("expedition seat unavailable")
		}
		planned[index] = seat.Actor
		profile, _, err := decodePlayerProfile(seat.Initial)
		if err != nil {
			return nil, err
		}
		point := e.spawnPoint(index, profile)
		addExpeditionNeighborhood(e, visible, grid.ChunkAt(0, point.X, point.Z))
		speed := profile.speed * int32(60) / int32(e.rate)
		if speed == 0 {
			speed = 80 * int32(60) / int32(e.rate)
		}
		requests, err := e.catalog.Prefetch(exploration.CollisionPrefetch{Envelope: movementEnvelope(point, speed)})
		if err != nil {
			return nil, err
		}
		demands = append(demands, exploration.CollisionDemand{
			Source: exploration.CollisionDemandSource{Kind: exploration.PlayerDemand, ID: uint64(seat.Actor)}, Requests: requests,
		})
	}
	// Observer changes already include the room's independent simulation grace.
	// Keep the collision set ready before a player or guard moves over a seam.
	for _, playerInput := range input.Players {
		seat := slices.Index(e.players, playerInput.Actor)
		if seat < 0 || (!playerInput.Observing && playerInput.Move == (netcode.Direction{})) {
			continue
		}
		player := e.fighters[seat]
		point := exploration.Point{X: player.x, Z: player.z}
		cell := grid.ChunkAt(0, player.x, player.z)
		addExpeditionNeighborhood(e, visible, cell)
		if player.health <= 0 && canExpeditionRespawn(e, playerInput.Actor, input.Commands, seat) {
			respawn := e.profiles[seat]
			respawn.fields &^= nativeProfilePosition
			point = e.spawnPoint(seat, respawn)
			addExpeditionNeighborhood(e, visible, grid.ChunkAt(0, point.X, point.Z))
		} else if playerInput.Move != (netcode.Direction{}) {
			next := exploration.Point{X: player.x + playerInput.Move.X*player.speed, Z: player.z + playerInput.Move.Z*player.speed}
			nextCell := grid.ChunkAt(0, next.X, next.Z)
			if nextCell != cell {
				// Confirm the prospective crossing with the shared movement solver.
				// An input held against a border wall must not keep unseen AI awake.
				touched, err := e.collisionRequests(point, player.speed)
				if err != nil {
					return nil, err
				}
				cells := make([]netcode.ChunkID, 0, len(touched))
				for _, tile := range touched {
					cells = append(cells, tile.Tile.Cell)
				}
				blocks := e.catalog.ClosedRectsForCells(cells, 0, e.worldObjects.active)
				arrival, ok := e.lib.stepMapMove(point, playerInput.Move.X, playerInput.Move.Z, player.speed, e.layout.Bounds, blocks)
				if !ok {
					return nil, fmt.Errorf("cannot prepare expedition boundary movement at tick %d", input.Tick)
				}
				addExpeditionNeighborhood(e, visible, grid.ChunkAt(0, arrival.X, arrival.Z))
			}
		}
		requests, err := e.catalog.Prefetch(exploration.CollisionPrefetch{Envelope: movementEnvelope(point, player.speed)})
		if err != nil {
			return nil, err
		}
		demands = append(demands, exploration.CollisionDemand{
			Source: exploration.CollisionDemandSource{Kind: exploration.PlayerDemand, ID: uint64(playerInput.Actor)}, Requests: requests,
		})
	}
	watch := make([]exploration.CollisionTileRequest, 0, len(visible))
	for cell := range visible {
		watch = append(watch, exploration.CollisionTileRequest{Tile: exploration.CollisionTile{Cell: cell}, Residency: exploration.ActiveSimulation})
	}
	demands = append(demands, exploration.CollisionDemand{
		Source: exploration.CollisionDemandSource{Kind: exploration.PlayerDemand}, Requests: watch,
	})
	if len(e.dungeonTiles) != 0 {
		demands = append(demands, exploration.CollisionDemand{
			Source: exploration.CollisionDemandSource{Kind: exploration.PlayerDemand, ID: ^uint64(0)}, Requests: e.dungeonTiles,
		})
	}
	for _, npc := range e.npcs[:e.last.npcCount] {
		point := exploration.Point{X: npc.fighter.x, Z: npc.fighter.z}
		// A windup finishing just outside the active area can still need a collider.
		requests, err := e.collisionRequests(point, npc.fighter.speed)
		if err != nil {
			return nil, err
		}
		demands = append(demands, exploration.CollisionDemand{
			Source: exploration.CollisionDemandSource{Kind: exploration.GuardDemand, ID: uint64(npc.code)}, Requests: requests,
		})
	}
	changes := r.demand.Sync(input.Tick, demands, exploration.CollisionDemandGrace{Collision: netcode.Tick(e.layout.CollisionGraceTicks())})
	if err := r.updateCollision(e, changes, doorsChanged); err != nil {
		return nil, err
	}
	active := make(map[netcode.ChunkID]struct{}, len(visible))
	r.demand.ForEach(func(tile exploration.CollisionTile, tier exploration.CollisionResidency) {
		if tile.Layer == 0 && tier == exploration.ActiveSimulation {
			active[tile.Cell] = struct{}{}
		}
	})
	if err := r.updateGuards(e, active); err != nil {
		return nil, err
	}
	objects, err := e.worldObjects.publish(e.catalog, e.catalog, grid, visible, mechanisms)
	if err != nil {
		return nil, err
	}
	// Each flight may change its region and each ready skill can launch once.
	// Portals can finish publishing on a later tick.
	reserved := len(e.projectiles.flights) + len(e.projectiles.actions)*len(e.players)
	published := r.publishPortals(e.catalog, visible, netcode.MaxRegionChangesPerTick-reserved-len(objects))
	r.visible = visible
	r.simulated = active
	r.status.SimulatedCells, r.status.CollisionTiles, r.status.DormantPositions = len(active), len(r.loaded), len(r.displaced)
	return append(published, objects...), nil
}

func (r *expeditionResidency) publishPortals(catalog *exploration.CollisionCatalog, visible map[netcode.ChunkID]struct{}, limit int) []netcode.RegionChange {
	for cell := range r.visible {
		if _, stays := visible[cell]; !stays {
			r.pendingPortals[cell] = 0
		}
	}
	for cell := range visible {
		if _, already := r.visible[cell]; !already {
			r.pendingPortals[cell] = catalog.PortalCount(cell)
		}
	}
	var published []netcode.RegionChange
	for _, cell := range slices.SortedFunc(maps.Keys(r.pendingPortals), compareExpeditionCells) {
		if len(published) == limit {
			break
		}
		current, wanted := r.publishedPortals[cell], r.pendingPortals[cell]
		budget := limit - len(published)
		if wanted > current {
			next := min(wanted, current+budget)
			published = catalog.AppendPortalChanges(published, cell, current, next, true)
			current = next
		} else if wanted < current {
			next := max(wanted, current-budget)
			published = catalog.AppendPortalChanges(published, cell, next, current, false)
			current = next
		}
		if current == 0 {
			delete(r.publishedPortals, cell)
		} else {
			r.publishedPortals[cell] = current
		}
		if current == wanted {
			delete(r.pendingPortals, cell)
		}
	}
	return published
}

func (e *expedition) spawnPoint(seat int, profile nativePlayerProfile) exploration.Point {
	point := e.layout.Camp
	if profile.fields&nativeProfilePosition != 0 {
		point = exploration.Point{X: profile.x, Z: profile.z}
	} else if seat > 0 {
		point.X -= int32(700 * (seat % 3))
		point.Z += int32(900 * (1 + seat/3))
	}
	bounds := e.layout.Bounds
	point.X = max(bounds.Min.X, min(bounds.Max.X, point.X))
	point.Z = max(bounds.Min.Z, min(bounds.Max.Z, point.Z))
	if !e.catalog.WalkableWithDoors(0, point, e.worldObjects.active) {
		return e.layout.Camp
	}
	return point
}

func movementEnvelope(p exploration.Point, speed int32) exploration.Rect {
	margin := max(speed, 1)
	return exploration.Rect{
		Min: exploration.Point{X: p.X - margin, Z: p.Z - margin},
		Max: exploration.Point{X: p.X + margin, Z: p.Z + margin},
	}
}

func (e *expedition) collisionRequests(p exploration.Point, speed int32) ([]exploration.CollisionTileRequest, error) {
	var requests []exploration.CollisionTileRequest
	err := e.catalog.ForEachTile(movementEnvelope(p, speed), 0, func(tile exploration.CollisionTile) bool {
		requests = append(requests, exploration.CollisionTileRequest{Tile: tile, Residency: exploration.CollisionOnly})
		return true
	})
	return requests, err
}

func addExpeditionNeighborhood(e *expedition, cells map[netcode.ChunkID]struct{}, center netcode.ChunkID) {
	e.RecordGrid().VisitNeighborhood(center, func(cell netcode.ChunkID) {
		if e.ChunkExists(cell) {
			cells[cell] = struct{}{}
		}
	})
}

func (r *expeditionResidency) updateCollision(e *expedition, changes []exploration.CollisionDemandChange, doorsChanged bool) error {
	baseChanged := doorsChanged
	for _, change := range changes {
		if change.Before < exploration.CollisionOnly && change.After >= exploration.CollisionOnly {
			r.loaded[change.Tile] = e.catalog.Blockers(change.Tile)
			baseChanged = baseChanged || change.Tile.Layer == 0
		}
		if change.Before >= exploration.CollisionOnly && change.After < exploration.CollisionOnly {
			delete(r.loaded, change.Tile)
			baseChanged = baseChanged || change.Tile.Layer == 0
		}
	}
	if !baseChanged {
		return nil
	}
	return r.installCollision(e)
}

func (r *expeditionResidency) installCollision(e *expedition) error {
	known := make(map[uint32]exploration.Rect)
	for tile, blocks := range r.loaded {
		if tile.Layer == 0 {
			for _, block := range blocks {
				if !block.IsOpen(e.worldObjects.active) {
					known[block.ID] = block.Bounds
				}
			}
		}
	}
	ids := slices.Sorted(maps.Keys(known))
	blocks := make([]exploration.Rect, 0, len(ids))
	for _, id := range ids {
		blocks = append(blocks, known[id])
	}
	if e.lib.setExpeditionCollision(e.handle, blocks, e.RecordGrid().CellSize) != 0 {
		return fmt.Errorf("cannot prepare expedition collision at tick %d", e.tick)
	}
	return nil
}

func canExpeditionRespawn(e *expedition, actor netcode.ActorID, commands []netcode.Command, seat int) bool {
	for _, command := range commands {
		if command.Actor == actor && command.Kind == ArenaRestart && len(command.Payload) == roundRevisionBytes &&
			binary.LittleEndian.Uint32(command.Payload) == e.revisions[seat] {
			return true
		}
	}
	return false
}

func (r *expeditionResidency) updateGuards(e *expedition, active map[netcode.ChunkID]struct{}) error {
	grid := e.RecordGrid()
	live := make(map[uint32]struct{}, int(e.last.npcCount))
	for _, npc := range e.npcs[:e.last.npcCount] {
		id := uint32(e.actorID(npc.code)-ArenaNPC) + 1
		point := exploration.Point{X: npc.fighter.x, Z: npc.fighter.z}
		cell := grid.ChunkAt(0, point.X, point.Z)
		// Another room can retire a boss after this room already started.
		// Let a locally defeated guard's corpse follow normal residency.
		if _, stays := active[cell]; stays && (!e.completedGuards[id] || npc.fighter.health <= 0) {
			live[id] = struct{}{}
			continue
		}
		switch e.lib.sleepExpeditionNPC(e.handle, npc.code) {
		case 0:
			if e.completedGuards[id] {
				continue
			}
			spawn := e.layout.Guards[id-1]
			r.recordParkedGuard(id, point, grid.ChunkAt(0, spawn.X, spawn.Z), cell)
		case 1:
			live[id] = struct{}{}
		default:
			return fmt.Errorf("cannot sleep expedition guard %d", id)
		}
	}
	// Ordinary guards keep their slots while their cells are warm. Preserve
	// enough headroom for nearby critical encounters even if ordinary guards
	// were seen first. Multi-encounter hotspots can also use any free slots.
	reserve := min(len(e.players), len(e.criticalGuards)-len(e.completedGuards), len(e.npcs))
	if len(e.criticalGuards) < len(e.layout.Guards) {
		reserve = min(reserve, len(e.npcs)-1)
	}
	ordinaryLimit := len(e.npcs) - reserve
	ordinary := 0
	for id := range live {
		if e.guardKind(id) == ordinaryGuard {
			ordinary++
		}
	}
	var available guardDemand
	if len(live) < len(e.npcs) {
		available = criticalGuard
		if ordinary < ordinaryLimit {
			available |= ordinaryGuard
		}
	}
	for cell := range r.pendingGuards {
		if _, stays := active[cell]; !stays {
			delete(r.pendingGuards, cell)
		}
	}
	var candidates []expeditionGuardCandidate
	for cell := range active {
		if _, warm := r.simulated[cell]; warm && r.pendingGuards[cell]&available == 0 {
			continue
		}
		delete(r.pendingGuards, cell)
		add := func(id uint32) {
			if _, already := live[id]; already || e.completedGuards[id] || !e.allowsGuard(id) {
				return
			}
			if instance := e.guardInstances[ArenaNPC+netcode.ActorID(id-1)]; instance.RespawnAt == ^netcode.Tick(0) ||
				instance.Defeat == 0 && instance.RespawnAt != 0 {
				return
			}
			kind := e.guardKind(id)
			if kind&available == 0 {
				r.pendingGuards[cell] |= kind
				return
			}
			candidates = append(candidates, expeditionGuardCandidate{id: id, cell: cell, kind: kind})
		}
		e.catalog.ForEachGuard(cell, func(guard exploration.GuardSpawn) {
			if _, parkedElsewhere := r.displaced[guard.ID]; !parkedElsewhere {
				add(guard.ID)
			}
		})
		for id := range r.parked[cell] {
			add(id)
		}
	}
	slices.SortFunc(candidates, func(a, b expeditionGuardCandidate) int {
		return cmp.Or(cmp.Compare(a.kind, b.kind), cmp.Compare(a.id, b.id))
	})
	for _, guard := range candidates {
		if len(live) >= len(e.npcs) || guard.kind == ordinaryGuard && ordinary >= ordinaryLimit {
			r.pendingGuards[guard.cell] |= guard.kind
			continue
		}
		id := guard.id
		// The core restores any saved position and HP for this stable id.
		if e.lib.wakeExpeditionNPC(e.handle, expeditionGuardCode(id), e.layout.Guards[id-1]) != 0 {
			return fmt.Errorf("cannot wake expedition guard %d", id)
		}
		live[id] = struct{}{}
		if guard.kind == ordinaryGuard {
			ordinary++
		}
		r.unparkGuard(id)
	}
	r.status.ActiveGuards = len(live)
	return nil
}

func (r *expeditionResidency) recordParkedGuard(id uint32, point exploration.Point, home, cell netcode.ChunkID) {
	if home != cell {
		if r.parked[cell] == nil {
			r.parked[cell] = make(map[uint32]exploration.Point)
		}
		r.parked[cell][id], r.displaced[id] = point, cell
	}
}

func (r *expeditionResidency) unparkGuard(id uint32) {
	if cell, found := r.displaced[id]; found {
		delete(r.displaced, id)
		delete(r.parked[cell], id)
		if len(r.parked[cell]) == 0 {
			delete(r.parked, cell)
		}
	}
}

func (e *expedition) guardKind(id uint32) guardDemand {
	if _, critical := e.criticalGuards[id]; critical {
		return criticalGuard
	}
	return ordinaryGuard
}

func compareExpeditionCells(a, b netcode.ChunkID) int {
	return cmp.Or(cmp.Compare(a.Space, b.Space), cmp.Compare(a.X, b.X), cmp.Compare(a.Z, b.Z))
}
