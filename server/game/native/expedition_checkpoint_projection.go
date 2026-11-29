//go:build amd64 && (windows || (linux && cgo))

package native

import (
	"cmp"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/projectile"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type expeditionResidencyImage struct {
	Watched          []netcode.ChunkID                  `json:",omitempty"`
	Visible          []netcode.ChunkID                  `json:",omitempty"`
	PendingGuards    []expeditionGuardDemandImage       `json:",omitempty"`
	PendingPortals   []expeditionPortalImage            `json:",omitempty"`
	PublishedPortals []expeditionPortalImage            `json:",omitempty"`
	Parked           []expeditionParkedGuard            `json:",omitempty"`
	Demand           []exploration.CollisionDemandLease `json:",omitempty"`
}

type expeditionGuardDemandImage struct {
	Cell  netcode.ChunkID
	Kinds guardDemand
}

type expeditionPortalImage struct {
	Cell  netcode.ChunkID
	Count int
}

type expeditionParkedGuard struct {
	ID       uint32
	Position exploration.Point
}

func (r *expeditionResidency) checkpoint() *expeditionResidencyImage {
	if r.watched == nil {
		return nil
	}
	saved := expeditionResidencyImage{Watched: slices.SortedFunc(maps.Keys(r.watched), compareExpeditionCells),
		Visible:        slices.SortedFunc(maps.Keys(r.visible), compareExpeditionCells),
		PendingPortals: capturePortalCells(r.pendingPortals), PublishedPortals: capturePortalCells(r.publishedPortals),
		Demand: r.demand.Leases()}
	for _, cell := range slices.SortedFunc(maps.Keys(r.pendingGuards), compareExpeditionCells) {
		saved.PendingGuards = append(saved.PendingGuards, expeditionGuardDemandImage{cell, r.pendingGuards[cell]})
	}
	for _, id := range slices.Sorted(maps.Keys(r.displaced)) {
		saved.Parked = append(saved.Parked, expeditionParkedGuard{id, r.parked[r.displaced[id]][id]})
	}
	return &saved
}

func capturePortalCells(counts map[netcode.ChunkID]int) []expeditionPortalImage {
	var saved []expeditionPortalImage
	for _, cell := range slices.SortedFunc(maps.Keys(counts), compareExpeditionCells) {
		saved = append(saved, expeditionPortalImage{cell, counts[cell]})
	}
	return saved
}

func (e *expedition) restoreResidency(saved *expeditionResidencyImage) error {
	if saved == nil {
		return nil
	}
	r := &e.residency
	var err error
	if r.watched, err = e.restoreCells(saved.Watched); err != nil {
		return err
	}
	if r.visible, err = e.restoreCells(saved.Visible); err != nil {
		return err
	}
	if r.pendingPortals, err = e.restorePortalCells(saved.PendingPortals, true); err != nil {
		return err
	}
	if r.publishedPortals, err = e.restorePortalCells(saved.PublishedPortals, false); err != nil {
		return err
	}
	r.parked = make(map[netcode.ChunkID]map[uint32]exploration.Point)
	r.displaced = make(map[uint32]netcode.ChunkID)
	grid := e.RecordGrid()
	for _, guard := range saved.Parked {
		cell := grid.ChunkAt(0, guard.Position.X, guard.Position.Z)
		if _, duplicate := r.displaced[guard.ID]; duplicate || guard.ID == 0 || guard.ID > uint32(len(e.layout.Guards)) ||
			!e.ChunkExists(cell) || !e.catalog.WalkableWithDoors(0, guard.Position, e.worldObjects.active) {
			return errors.New("invalid parked guard in expedition checkpoint")
		}
		if r.parked[cell] == nil {
			r.parked[cell] = make(map[uint32]exploration.Point)
		}
		r.parked[cell][guard.ID], r.displaced[guard.ID] = guard.Position, cell
	}
	if err := r.demand.RestoreLeases(e.tick, saved.Demand); err != nil {
		return err
	}
	r.loaded = make(map[exploration.CollisionTile][]exploration.CollisionBlocker)
	r.simulated = make(map[netcode.ChunkID]struct{})
	for _, entry := range saved.Demand {
		if !e.catalog.HasTile(entry.Tile) {
			return errors.New("unknown collision tile in expedition checkpoint")
		}
		if entry.Current >= exploration.CollisionOnly {
			r.loaded[entry.Tile] = e.catalog.Blockers(entry.Tile)
		}
		if entry.Tile.Layer == 0 && entry.Current == exploration.ActiveSimulation {
			r.simulated[entry.Tile.Cell] = struct{}{}
		}
	}
	r.pendingGuards = make(map[netcode.ChunkID]guardDemand, len(saved.PendingGuards))
	for _, entry := range saved.PendingGuards {
		if _, active := r.simulated[entry.Cell]; !active || r.pendingGuards[entry.Cell] != 0 ||
			entry.Kinds == 0 || entry.Kinds&^(criticalGuard|ordinaryGuard) != 0 {
			return errors.New("invalid pending guard cell in expedition checkpoint")
		}
		r.pendingGuards[entry.Cell] = entry.Kinds
	}
	r.status.SimulatedCells, r.status.CollisionTiles, r.status.DormantPositions = len(r.simulated), len(r.loaded), len(r.displaced)
	return r.installCollision(e)
}

func (e *expedition) restoreCells(cells []netcode.ChunkID) (map[netcode.ChunkID]struct{}, error) {
	index := make(map[netcode.ChunkID]struct{}, len(cells))
	for _, cell := range cells {
		if _, duplicate := index[cell]; duplicate || !e.ChunkExists(cell) {
			return nil, errors.New("invalid cell in expedition checkpoint")
		}
		index[cell] = struct{}{}
	}
	return index, nil
}

func (e *expedition) restorePortalCells(saved []expeditionPortalImage, pending bool) (map[netcode.ChunkID]int, error) {
	cells := make(map[netcode.ChunkID]int, len(saved))
	for _, entry := range saved {
		if _, duplicate := cells[entry.Cell]; duplicate || !e.ChunkExists(entry.Cell) ||
			entry.Count < 0 || !pending && entry.Count == 0 || entry.Count > e.catalog.PortalCount(entry.Cell) {
			return nil, errors.New("invalid portal projection in expedition checkpoint")
		}
		cells[entry.Cell] = entry.Count
	}
	return cells, nil
}

type expeditionMechanismImage struct {
	Active    []string                       `json:",omitempty"`
	Published []expeditionPublishedMechanism `json:",omitempty"`
	OpenDoors []string                       `json:",omitempty"`
	Pending   []netcode.RegionUpdateRequest  `json:",omitempty"`
}

type expeditionPublishedMechanism struct {
	Key    string
	Active bool
}

func (r *expeditionWorldObjects) checkpoint() *expeditionMechanismImage {
	if r.active == nil {
		return nil
	}
	saved := expeditionMechanismImage{Active: slices.Sorted(maps.Keys(r.active)), Pending: r.pending.Pending(),
		OpenDoors: slices.Sorted(maps.Keys(r.doors))}
	for _, key := range slices.Sorted(maps.Keys(r.resident)) {
		saved.Published = append(saved.Published, expeditionPublishedMechanism{key, r.resident[key].active})
	}
	return &saved
}

func (e *expedition) restoreMechanisms(saved *expeditionMechanismImage) error {
	if saved == nil {
		return nil
	}
	if len(e.layout.WorldObjects) == 0 {
		return errors.New("expedition mechanism checkpoint has no regional world")
	}
	r := &e.worldObjects
	r.active = make(map[string]bool, len(saved.Active))
	r.resident = make(map[string]*expeditionMechanismProjection, len(saved.Published))
	r.doors = make(map[string]bool, len(saved.OpenDoors))
	r.pending = new(netcode.RegionUpdateQueue)
	for _, key := range saved.Active {
		if r.active[key] {
			return errors.New("duplicate active mechanism in expedition checkpoint")
		}
		r.active[key] = true
	}
	for _, key := range saved.OpenDoors {
		if !e.catalog.DefinesPuzzleDoor(key) || r.doors[key] {
			return errors.New("invalid open door in expedition checkpoint")
		}
		r.doors[key] = true
	}
	for _, item := range saved.Published {
		object, ok := e.catalog.WorldObject(item.Key)
		if !ok || r.resident[item.Key] != nil {
			return errors.New("invalid published mechanism in expedition checkpoint")
		}
		view := object.MechanismView(e.catalog.WorldObjectGraphID(item.Key), item.Active)
		binder, err := view.BindStateGraph(0)
		if err != nil {
			return err
		}
		if _, err := binder.AppendRegionChanges(nil, 0, object.Position.X, object.Position.Z); err != nil {
			return err
		}
		r.resident[item.Key] = &expeditionMechanismProjection{view, binder, item.Active}
	}
	pending := make(map[string]bool, len(saved.Pending))
	for _, item := range saved.Pending {
		if door, ok := strings.CutPrefix(item.Key, doorQueuePrefix); ok {
			if !e.catalog.DefinesPuzzleDoor(door) || pending[item.Key] || item.Remove != !r.active[door] || r.doors[door] == r.active[door] {
				return errors.New("invalid pending door in expedition checkpoint")
			}
			r.pending.Schedule(item.Key, item.Remove)
			pending[item.Key] = true
			continue
		}
		_, known := e.catalog.WorldObject(item.Key)
		if !known || pending[item.Key] || item.Remove && r.resident[item.Key] == nil {
			return errors.New("invalid pending mechanism in expedition checkpoint")
		}
		r.pending.Schedule(item.Key, item.Remove)
		pending[item.Key] = true
	}
	for _, keys := range []map[string]bool{r.active, r.doors} {
		for key := range keys {
			if e.catalog.DefinesPuzzleDoor(key) && r.active[key] != r.doors[key] && !pending[doorQueuePrefix+key] {
				return errors.New("missing pending door in expedition checkpoint")
			}
		}
	}
	return nil
}

type expeditionProjectileImage struct {
	Flights          []expeditionArrowImage    `json:",omitempty"`
	Cooldowns        []expeditionCooldownImage `json:",omitempty"`
	ChargedCooldowns []expeditionCooldownImage `json:",omitempty"`
	Charges          []expeditionChargeImage   `json:",omitempty"`
	NextID           uint64                    `json:",omitempty"`
}

type expeditionArrowImage struct {
	Flight         projectile.Flight
	Seat           int
	Revision       uint32
	Sequence       uint64
	AnchorTick     netcode.Tick
	AnchorPosition projectile.Point
	Charged        bool `json:",omitempty"`
}

type expeditionCooldownImage struct {
	Seat  int
	Owner netcode.ActorID
	Until netcode.Tick
}

type expeditionChargeImage struct {
	Seat        int
	Owner       netcode.ActorID
	Revision    uint32
	Sequence    uint64
	ReleaseTick netcode.Tick
	Velocity    projectile.Point
}

func (p *expeditionProjectiles) checkpoint() expeditionProjectileImage {
	saved := expeditionProjectileImage{NextID: p.nextID}
	for _, arrow := range p.flights {
		saved.Flights = append(saved.Flights, expeditionArrowImage{arrow.Flight, arrow.seat, arrow.revision, arrow.sequence, arrow.anchorTick, arrow.anchorPosition, arrow.charged})
	}
	saved.Cooldowns = saveExpeditionCooldowns(p.cooldowns)
	saved.ChargedCooldowns = saveExpeditionCooldowns(p.chargedCooldowns)
	for seat, charge := range p.charges {
		if charge.owner != 0 {
			saved.Charges = append(saved.Charges, expeditionChargeImage{seat, charge.owner, charge.revision,
				charge.sequence, charge.releaseTick, charge.velocity})
		}
	}
	return saved
}

func saveExpeditionCooldowns(cooldowns []expeditionBowCooldown) []expeditionCooldownImage {
	var saved []expeditionCooldownImage
	for seat, cooldown := range cooldowns {
		if cooldown.owner != 0 {
			saved = append(saved, expeditionCooldownImage{seat, cooldown.owner, cooldown.until})
		}
	}
	return saved
}

func (e *expedition) restoreProjectiles(saved expeditionProjectileImage) error {
	p := &e.projectiles
	if len(saved.Flights) > p.skills.ProjectileCapacity(len(e.players)) || len(saved.Cooldowns) > len(e.players) ||
		len(saved.ChargedCooldowns) > len(e.players) || len(saved.Charges) > len(e.players) {
		return errors.New("expedition checkpoint exceeds projectile capacity")
	}
	p.nextID = saved.NextID
	grid := e.RecordGrid()
	ordinary, charged := make([]int, len(e.players)), make([]int, len(e.players))
	var previous uint64
	for _, shot := range saved.Flights {
		flight := shot.Flight
		skill := p.skill(shot.Charged)
		cell := grid.ChunkAt(flight.Space, flight.Position.X, flight.Position.Z)
		anchor := grid.ChunkAt(flight.Space, shot.AnchorPosition.X, shot.AnchorPosition.Z)
		position := exploration.Point{X: flight.Position.X, Z: flight.Position.Z}
		anchorPosition := exploration.Point{X: shot.AnchorPosition.X, Z: shot.AnchorPosition.Z}
		if shot.Seat < 0 || shot.Seat >= len(e.players) || flight.ID <= previous || flight.ID > p.nextID ||
			flight.Owner == 0 || e.players[shot.Seat] != flight.Owner || e.revisions[shot.Seat] != shot.Revision ||
			shot.Charged && !e.chargedBow[shot.Seat] ||
			shot.AnchorTick == 0 || shot.AnchorTick > e.tick || flight.ExpiresAt <= e.tick ||
			flight.ExpiresAt-shot.AnchorTick > skill.LifetimeTicks(e.rate) ||
			flight.Velocity == (projectile.Point{}) || cell != anchor || !e.ChunkExists(cell) ||
			!e.layout.Bounds.Contains(position) || !e.layout.Bounds.Contains(anchorPosition) {
			return errors.New("invalid projectile in expedition checkpoint")
		}
		counts := ordinary
		if shot.Charged {
			counts = charged
		}
		counts[shot.Seat]++
		if counts[shot.Seat] > skill.MaxLiveFlights() {
			return errors.New("projectile seat exceeds its flight timings in expedition checkpoint")
		}
		p.flights = append(p.flights, expeditionArrow{flight, shot.Seat, shot.Revision, shot.Sequence, shot.AnchorTick, shot.AnchorPosition, shot.Charged})
		previous = flight.ID
	}
	if err := e.restoreExpeditionCooldowns(saved.Cooldowns, p.cooldowns); err != nil {
		return err
	}
	if err := e.restoreExpeditionCooldowns(saved.ChargedCooldowns, p.chargedCooldowns); err != nil {
		return err
	}
	for _, charge := range saved.Charges {
		seat := charge.Seat
		if seat < 0 || seat >= len(e.players) || charge.Owner == 0 || charge.Owner != e.players[seat] ||
			!e.chargedBow[seat] || p.charges[seat].owner != 0 || charge.Revision != e.revisions[seat] ||
			charge.ReleaseTick <= e.tick || charge.ReleaseTick-e.tick > p.skills.Charged.ChargeTicks(e.rate) ||
			charge.Velocity == (projectile.Point{}) || p.chargedCooldowns[seat].until > e.tick {
			return errors.New("invalid charge in expedition checkpoint")
		}
		p.charges[seat] = expeditionCharge{charge.Owner, charge.Revision, charge.Sequence, charge.ReleaseTick, charge.Velocity}
	}
	return nil
}

func (e *expedition) restoreExpeditionCooldowns(saved []expeditionCooldownImage, cooldowns []expeditionBowCooldown) error {
	for _, item := range saved {
		if item.Seat < 0 || item.Seat >= len(cooldowns) || cooldowns[item.Seat].owner != 0 ||
			item.Owner == 0 || item.Owner != e.players[item.Seat] || item.Until == 0 || item.Until > e.tick+netcode.Tick(600*e.rate) {
			return errors.New("invalid bow cooldown in expedition checkpoint")
		}
		cooldowns[item.Seat] = expeditionBowCooldown{item.Owner, item.Until}
	}
	return nil
}

func (e *expedition) regionSeed() []netcode.RegionChange {
	var changes []netcode.RegionChange
	for cell, count := range e.residency.publishedPortals {
		changes = e.catalog.AppendPortalChanges(changes, cell, 0, count, true)
	}
	for _, mechanism := range e.worldObjects.resident {
		changes = mechanism.binder.AppendRegionSeed(changes)
	}
	for key := range e.worldObjects.doors {
		changes = e.catalog.AppendDoorChanges(changes, key, true)
	}
	for _, arrow := range e.projectiles.flights {
		changes = append(changes, arrow.regionRecord())
	}
	slices.SortFunc(changes, func(a, b netcode.RegionChange) int {
		return cmp.Or(cmp.Compare(a.Record.Collection, b.Record.Collection), cmp.Compare(a.Record.ID, b.Record.ID))
	})
	return changes
}
