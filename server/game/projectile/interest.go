package projectile

import "github.com/kiroeko/astra-wanderer/server/platform/core/netcode"

// VisitCells walks the sweep, including both adjacent cells when the sweep
// meets a corner. It stops immediately when visit returns false. The world
// bounds flight speed so a single call has a bounded number of cells.
func VisitCells(grid netcode.RecordGrid, space uint32, path Segment, visit func(netcode.ChunkID) bool) {
	if grid.CellSize <= 0 {
		return
	}
	size := int64(grid.CellSize)
	cell := grid.ChunkAt(space, path.From.X, path.From.Z)
	last := grid.ChunkAt(space, path.To.X, path.To.Z)
	x := newAxis(path.From.X, path.To.X, cell.X, size)
	z := newAxis(path.From.Z, path.To.Z, cell.Z, size)
	for visit(cell) && cell != last {
		switch {
		case cell.Z == last.Z:
			cell.X += x.step
			x.next += size
		case cell.X == last.X:
			cell.Z += z.step
			z.next += size
		default:
			order := x.crossing().compare(z.crossing())
			if order == 0 && (!visit(netcode.ChunkID{Space: space, X: cell.X + x.step, Z: cell.Z}) ||
				!visit(netcode.ChunkID{Space: space, X: cell.X, Z: cell.Z + z.step})) {
				return
			}
			if order <= 0 {
				cell.X += x.step
				x.next += size
			}
			if order >= 0 {
				cell.Z += z.step
				z.next += size
			}
		}
	}
}

type sweepAxis struct {
	step, next, travel int64
}

func newAxis(from, to int32, cell, size int64) sweepAxis {
	p := int64(from)
	delta := int64(to) - p
	if delta < 0 {
		return sweepAxis{-1, p - cell*size, -delta}
	}
	return sweepAxis{1, (cell+1)*size - p, delta}
}

func (a sweepAxis) crossing() fraction {
	return fraction{uint64(a.next), uint64(a.travel)}
}

// IntersectsView finds even a piece of flight that passes completely through
// an observer's AOI between snapshots. The observer and projectile use the
// same cell numbers and space isolation as all other region records.
func IntersectsView(grid netcode.RecordGrid, observer netcode.ActorState, space uint32, path Segment) bool {
	if observer.Space != space || grid.CellSize <= 0 {
		return false
	}
	center := grid.ChunkAt(observer.Space, observer.X, observer.Z)
	radius := int64(grid.Radius)
	shown := false
	VisitCells(grid, space, path, func(cell netcode.ChunkID) bool {
		shown = cell.X >= center.X-radius && cell.X <= center.X+radius &&
			cell.Z >= center.Z-radius && cell.Z <= center.Z+radius
		return !shown
	})
	return shown
}
