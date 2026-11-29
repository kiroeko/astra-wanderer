package exploration

import (
	"errors"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type CollisionDemandKind uint8

const (
	PlayerDemand CollisionDemandKind = iota + 1
	GuardDemand
	TransitionDemand
	ProjectileDemand
)

// A focus ID is scoped by its kind. An actor and an unrelated projectile can
// use the same ID without sharing their requests or releasing each other.
type CollisionDemandSource struct {
	Kind CollisionDemandKind
	ID   uint64
}

type CollisionDemand struct {
	Source   CollisionDemandSource
	Requests []CollisionTileRequest
}

type CollisionDemandGrace struct {
	Collision, Simulation netcode.Tick
}

type CollisionDemandChange struct {
	Tile          CollisionTile
	Before, After CollisionResidency
}

type collisionLease struct {
	wanted, current                 CollisionResidency
	collisionUntil, simulationUntil netcode.Tick
}

// CollisionDemandSet is owned by one room's authoritative tick loop. Source
// requests are independent; collision and simulation age independently when
// their last source leaves. Result-only requests have no grace.
type CollisionDemandSet struct {
	sources map[CollisionDemandSource][]CollisionTileRequest
	wanted  map[CollisionTile]CollisionResidency
	leases  map[CollisionTile]collisionLease
}

// CollisionDemandLease is the acquired tier and remaining grace of a tile.
// Requests can be supplied again on the first Sync after restoration.
type CollisionDemandLease struct {
	Tile                            CollisionTile
	Wanted, Current                 CollisionResidency
	CollisionUntil, SimulationUntil netcode.Tick
}

func (s *CollisionDemandSet) Leases() []CollisionDemandLease {
	leases := make([]CollisionDemandLease, 0, len(s.leases))
	for tile, lease := range s.leases {
		leases = append(leases, CollisionDemandLease{tile, lease.wanted, lease.current, lease.collisionUntil, lease.simulationUntil})
	}
	slices.SortFunc(leases, func(a, b CollisionDemandLease) int { return compareCollisionTiles(a.Tile, b.Tile) })
	return leases
}

// RestoreLeases installs a completed tick's collision state. Call Sync next
// with the complete focus set, which replaces the previous source requests.
func (s *CollisionDemandSet) RestoreLeases(tick netcode.Tick, leases []CollisionDemandLease) error {
	next := make(map[CollisionTile]collisionLease, len(leases))
	for _, saved := range leases {
		current := saved.Wanted
		if tick < saved.SimulationUntil {
			current = ActiveSimulation
		} else if tick < saved.CollisionUntil {
			current = max(current, CollisionOnly)
		}
		if _, duplicate := next[saved.Tile]; duplicate || saved.Current != current || current < ResultOnly || current > ActiveSimulation ||
			saved.Wanted > ActiveSimulation || saved.Wanted >= CollisionOnly && saved.CollisionUntil != 0 ||
			saved.Wanted >= ActiveSimulation && saved.SimulationUntil != 0 {
			return errors.New("invalid saved collision demand lease")
		}
		next[saved.Tile] = collisionLease{saved.Wanted, saved.Current, saved.CollisionUntil, saved.SimulationUntil}
	}
	*s = CollisionDemandSet{leases: next, wanted: make(map[CollisionTile]CollisionResidency, len(next))}
	return nil
}

func (s *CollisionDemandSet) Replace(source CollisionDemandSource, requests []CollisionTileRequest) {
	if len(requests) == 0 {
		s.Release(source)
		return
	}
	if s.sources == nil {
		s.sources = make(map[CollisionDemandSource][]CollisionTileRequest)
	}
	s.sources[source] = append(s.sources[source][:0], requests...)
}

func (s *CollisionDemandSet) Release(source CollisionDemandSource) {
	delete(s.sources, source)
}

// Sync supplies the complete focus set for a tick. Multiple entries for the
// same focus append requests; any omitted focus is released. A room using
// event-shaped sources can use Replace/Release followed by Update instead.
func (s *CollisionDemandSet) Sync(tick netcode.Tick, demands []CollisionDemand, grace CollisionDemandGrace) []CollisionDemandChange {
	seen := make(map[CollisionDemandSource]struct{}, len(demands))
	for _, demand := range demands {
		if _, appended := seen[demand.Source]; appended {
			s.Replace(demand.Source, append(s.sources[demand.Source], demand.Requests...))
		} else {
			s.Replace(demand.Source, demand.Requests)
			seen[demand.Source] = struct{}{}
		}
	}
	for source := range s.sources {
		if _, found := seen[source]; !found {
			s.Release(source)
		}
	}
	return s.Update(tick, grace)
}

// Update evaluates sources and leases at an authoritative, nondecreasing tick.
// Lease changes are sorted for deterministic publication and native calls.
func (s *CollisionDemandSet) Update(tick netcode.Tick, grace CollisionDemandGrace) []CollisionDemandChange {
	if s.wanted == nil {
		s.wanted = make(map[CollisionTile]CollisionResidency)
		s.leases = make(map[CollisionTile]collisionLease)
	}
	clear(s.wanted)
	for _, requests := range s.sources {
		for _, request := range requests {
			if request.Residency >= ResultOnly && request.Residency <= ActiveSimulation {
				s.wanted[request.Tile] = max(s.wanted[request.Tile], request.Residency)
			}
		}
	}
	for tile := range s.wanted {
		if _, found := s.leases[tile]; !found {
			s.leases[tile] = collisionLease{}
		}
	}
	var changes []CollisionDemandChange
	for tile, lease := range s.leases {
		wanted := s.wanted[tile]
		before := lease.current
		lease.collisionUntil = demandDeadline(lease.collisionUntil, lease.wanted, wanted, CollisionOnly, tick, grace.Collision)
		lease.simulationUntil = demandDeadline(lease.simulationUntil, lease.wanted, wanted, ActiveSimulation, tick, grace.Simulation)
		lease.wanted, lease.current = wanted, wanted
		if tick < lease.simulationUntil {
			lease.current = ActiveSimulation
		} else if tick < lease.collisionUntil {
			lease.current = max(lease.current, CollisionOnly)
		}
		if before != lease.current {
			changes = append(changes, CollisionDemandChange{Tile: tile, Before: before, After: lease.current})
		}
		if lease.current == 0 {
			delete(s.leases, tile)
		} else {
			s.leases[tile] = lease
		}
	}
	slices.SortFunc(changes, func(a, b CollisionDemandChange) int { return compareCollisionTiles(a.Tile, b.Tile) })
	return changes
}

func demandDeadline(until netcode.Tick, before, wanted, tier CollisionResidency, tick, grace netcode.Tick) netcode.Tick {
	if wanted >= tier {
		return 0
	}
	if before >= tier {
		return tick + min(grace, ^netcode.Tick(0)-tick)
	}
	return until
}

func (s *CollisionDemandSet) Tier(tile CollisionTile) CollisionResidency {
	return s.leases[tile].current
}

// ForEach visits current tile tiers in unspecified order. Consumers producing
// an ordered frame use Update's ordered changes or order their selected data.
func (s *CollisionDemandSet) ForEach(visit func(CollisionTile, CollisionResidency)) {
	for tile, lease := range s.leases {
		visit(tile, lease.current)
	}
}
