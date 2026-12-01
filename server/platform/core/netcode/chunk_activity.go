package netcode

import (
	"cmp"
	"math"
	"slices"
)

// ChunkID identifies a horizontal cell in one network space. Physical surfaces
// and height within that cell belong to the world.
type ChunkID struct {
	Space uint32
	X, Z  int64
}

func (g RecordGrid) ChunkAt(space uint32, x, z int32) ChunkID {
	c := g.cell(space, x, z)
	return ChunkID{c.space, c.x, c.z}
}

// VisitNeighborhood applies the same inclusive cell rule used by the room's
// observer counts. The world can exclude cells outside its authored map.
func (g RecordGrid) VisitNeighborhood(center ChunkID, visit func(ChunkID)) {
	g.visitCells(regionCell{center.Space, center.X, center.Z}, func(cell regionCell) {
		visit(ChunkID{cell.space, cell.x, cell.z})
	})
}

// ViewBounds returns the inclusive world-coordinate rectangle for an AOI.
// It is useful for indexed storage queries on the observer's own space.
func (g RecordGrid) ViewBounds(observer ActorState) (minX, minZ, maxX, maxZ int32) {
	center := g.cell(observer.Space, observer.X, observer.Z)
	radius, size := int64(g.Radius), int64(g.CellSize)
	bounds := func(cell int64) (int32, int32) {
		return int32(max(int64(math.MinInt32), (cell-radius)*size)),
			int32(min(int64(math.MaxInt32), (cell+radius+1)*size-1))
	}
	minX, maxX = bounds(center.x)
	minZ, maxZ = bounds(center.z)
	return
}

// ChunkWorld opts into deterministic wake/sleep inputs. ChunkExists must be a
// cheap, immutable catalog lookup. The room only probes changed neighborhoods.
type ChunkWorld interface {
	RegionalWorld
	ChunkExists(ChunkID) bool
}

type ChunkChange struct {
	Cell  ChunkID
	Awake bool
}

type chunkActivity struct {
	centers  map[ActorID]regionCell
	resident map[regionCell]int // positive watcher count, or zero during grace
	deadline map[regionCell]Tick
	expiring map[Tick]map[regionCell]struct{}
}

func (a *chunkActivity) update(r *Room, catalog ChunkWorld, ids []ActorID, actors []ActorState) []ChunkChange {
	return a.updateAt(catalog, r.latest.regions.grid, r.tick, ids, actors, func(id ActorID) bool {
		s := r.seats[id]
		return s != nil && s.peer != nil && s.welcomed && !s.peer.gone.Load() && !s.peer.stop.Load()
	})
}

func (a *chunkActivity) updateAt(catalog ChunkWorld, grid RecordGrid, tick Tick, ids []ActorID, actors []ActorState, observes func(ActorID) bool) []ChunkChange {
	if a.centers == nil {
		a.centers = make(map[ActorID]regionCell)
		a.resident = make(map[regionCell]int)
		a.deadline = make(map[regionCell]Tick)
		a.expiring = make(map[Tick]map[regionCell]struct{})
	}
	// Aggregate all moves before changing residency. If watchers exchange
	// places in the same tick, their common chunks stay continuously awake.
	delta := make(map[regionCell]int)
	adjust := func(center regionCell, count int) {
		grid.visitCells(center, func(c regionCell) {
			if catalog.ChunkExists(ChunkID{c.space, c.x, c.z}) {
				delta[c] += count
			}
		})
	}
	for _, id := range ids {
		actor, found := findControlledActor(actors, id)
		old, tracked := a.centers[id]
		if !found || !observes(id) {
			if tracked {
				adjust(old, -1)
				delete(a.centers, id)
			}
			continue
		}
		next := grid.cell(actor.Space, actor.X, actor.Z)
		if tracked && old == next {
			continue
		}
		if tracked {
			adjust(old, -1)
		}
		adjust(next, 1)
		a.centers[id] = next
	}
	for id, old := range a.centers {
		if _, present := slices.BinarySearch(ids, id); !present {
			adjust(old, -1)
			delete(a.centers, id)
		}
	}
	var changes []ChunkChange
	emit := func(c regionCell, awake bool) {
		changes = append(changes, ChunkChange{ChunkID{c.space, c.x, c.z}, awake})
	}
	for c, d := range delta {
		if d == 0 {
			continue
		}
		count, awake := a.resident[c]
		a.resident[c] = count + d
		if !awake {
			emit(c, true)
		}
		if until, waiting := a.deadline[c]; waiting {
			delete(a.expiring[until], c)
			if len(a.expiring[until]) == 0 {
				delete(a.expiring, until)
			}
			delete(a.deadline, c)
		}
		if a.resident[c] == 0 {
			until := tick + Tick(grid.IdleGraceTicks)
			if a.expiring[until] == nil {
				a.expiring[until] = make(map[regionCell]struct{})
			}
			a.expiring[until][c] = struct{}{}
			a.deadline[c] = until
		}
	}
	for c := range a.expiring[tick] {
		delete(a.resident, c)
		delete(a.deadline, c)
		emit(c, false)
	}
	delete(a.expiring, tick)
	slices.SortFunc(changes, func(a, b ChunkChange) int { return compareChunkID(a.Cell, b.Cell) })
	return changes
}

func compareChunkID(a, b ChunkID) int {
	return cmp.Or(cmp.Compare(a.Space, b.Space), cmp.Compare(a.X, b.X), cmp.Compare(a.Z, b.Z))
}

func (g RecordGrid) visitCells(center regionCell, visit func(regionCell)) {
	r := int64(g.Radius)
	for x := center.x - r; x <= center.x+r; x++ {
		for z := center.z - r; z <= center.z+r; z++ {
			visit(regionCell{center.space, x, z})
		}
	}
}
