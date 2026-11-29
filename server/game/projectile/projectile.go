// Package projectile advances an authoritative point projectile on the room's
// simulation clock. The world supplies collision candidates and owns damage.
package projectile

import (
	"cmp"
	"math"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type Point struct{ X, Z int32 }

type Segment struct{ From, To Point }

type Rect struct{ Min, Max Point }

// Collider is a blocking surface if Target is zero, or a target's hitbox.
// Candidates already passed the world's height and interaction policy.
type Collider struct {
	Bounds Rect
	Target netcode.ActorID
}

type Flight struct {
	ID        uint64
	Owner     netcode.ActorID
	Space     uint32
	Position  Point
	Velocity  Point // world units per simulation tick
	ExpiresAt netcode.Tick
}

type StopReason uint8

const (
	Flying StopReason = iota
	Blocked
	Hit
	Expired
)

type Result struct {
	Path   Segment
	Stop   StopReason
	Target netcode.ActorID
}

// Advance tests the entire movement segment for this tick. The final tick
// still permits a hit. Equal-time ties prefer an obstacle, then the lowest
// actor ID, independent of iteration order and duplicate broad-phase entries.
func (f *Flight) Advance(tick netcode.Tick, bounds Rect, visit func(Segment, func(Collider))) Result {
	stationary := Segment{From: f.Position, To: f.Position}
	if tick > f.ExpiresAt {
		return Result{Path: stationary, Stop: Expired}
	}
	if !bounds.contains(f.Position) {
		return Result{Path: stationary, Stop: Blocked}
	}
	x, z := int64(f.Position.X)+int64(f.Velocity.X), int64(f.Position.Z)+int64(f.Velocity.Z)
	if x < math.MinInt32 || x > math.MaxInt32 || z < math.MinInt32 || z > math.MaxInt32 {
		return Result{Path: stationary, Stop: Blocked}
	}

	path := Segment{From: f.Position, To: Point{int32(x), int32(z)}}
	_, end, _ := bounds.interval(path)
	result := Result{Stop: Flying}
	if !bounds.contains(path.To) {
		result.Stop = Blocked
	}
	if tick == f.ExpiresAt && result.Stop == Flying {
		result.Stop = Expired
	}
	if visit != nil {
		// Pass the original segment to the broad phase so rounding the map
		// boundary to an integer cannot change which cells are queried.
		visit(path, func(candidate Collider) {
			entry, _, ok := candidate.Bounds.interval(path)
			if !ok {
				return
			}
			switch timeOrder := entry.compare(end); {
			case timeOrder > 0:
				return
			case timeOrder == 0 && result.Stop == Blocked:
				return
			case timeOrder == 0 && result.Stop == Hit && candidate.Target >= result.Target:
				return
			}
			end, result.Target = entry, candidate.Target
			result.Stop = Blocked
			if candidate.Target != 0 {
				result.Stop = Hit
			}
		})
	}
	f.Position = path.at(end)
	result.Path = Segment{From: path.From, To: f.Position}
	return result
}

func (r Rect) contains(p Point) bool {
	return p.X >= r.Min.X && p.X <= r.Max.X && p.Z >= r.Min.Z && p.Z <= r.Max.Z
}

// Intersects reports any contact of a closed rectangle with the segment.
func (r Rect) Intersects(path Segment) bool {
	_, _, ok := r.interval(path)
	return ok
}

// Slab intersection uses an exact fraction of the segment, avoiding rounding
// a near-wall target ahead of the wall. Each term is the difference of two
// int32 positions. Products are bounded by (2^32-1)^2 and fit in uint64.
type fraction struct{ num, den uint64 }

func (t fraction) compare(other fraction) int {
	return cmp.Compare(t.num*other.den, other.num*t.den)
}

func (r Rect) interval(path Segment) (entry, end fraction, ok bool) {
	entry, end = fraction{0, 1}, fraction{1, 1}
	x := intersectAxis(path.From.X, path.To.X, r.Min.X, r.Max.X, &entry, &end)
	z := x && intersectAxis(path.From.Z, path.To.Z, r.Min.Z, r.Max.Z, &entry, &end)
	return entry, end, z && entry.compare(end) <= 0
}

func intersectAxis(from, to, low, high int32, entry, end *fraction) bool {
	if low > high {
		return false
	}
	delta := int64(to) - int64(from)
	if delta == 0 {
		return from >= low && from <= high
	}
	near, far := int64(low)-int64(from), int64(high)-int64(from)
	if delta < 0 {
		delta, near, far = -delta, -far, -near
	}
	if far < 0 || near > delta {
		return false
	}
	if near > 0 {
		possible := fraction{uint64(near), uint64(delta)}
		if possible.compare(*entry) > 0 {
			*entry = possible
		}
	}
	if far < delta {
		possible := fraction{uint64(far), uint64(delta)}
		if possible.compare(*end) < 0 {
			*end = possible
		}
	}
	return true
}

func (path Segment) at(t fraction) Point {
	coord := func(from, to int32) int32 {
		if to >= from {
			distance := uint64(int64(to) - int64(from))
			return int32(int64(from) + int64(distance*t.num/t.den))
		}
		distance := uint64(int64(from) - int64(to))
		travel := distance * t.num
		whole := travel / t.den
		if travel%t.den != 0 {
			whole++ // Floor the coordinate so the impact stays in the correct signed cell.
		}
		return int32(int64(from) - int64(whole))
	}
	return Point{coord(path.From.X, path.To.X), coord(path.From.Z, path.To.Z)}
}
