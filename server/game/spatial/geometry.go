// Package spatial defines game volumes in the shared simulation's coordinate system.
package spatial

import "math"

// Point is measured in simulation units (1,000 units per meter).
type Point struct {
	X int32 `json:"x"`
	Y int32 `json:"y"`
	Z int32 `json:"z"`
}

func (p Point) Add(q Point) Point { return Point{p.X + q.X, p.Y + q.Y, p.Z + q.Z} }
func (p Point) Sub(q Point) Point { return Point{p.X - q.X, p.Y - q.Y, p.Z - q.Z} }

func (p Point) Near(q Point, radius int32) bool {
	limit := int64(radius)
	dx, dy, dz := int64(p.X)-int64(q.X), int64(p.Y)-int64(q.Y), int64(p.Z)-int64(q.Z)
	if dx < -limit || dx > limit || dy < -limit || dy > limit || dz < -limit || dz > limit {
		return false
	}
	return uint64(dx*dx)+uint64(dy*dy)+uint64(dz*dz) <= uint64(limit*limit)
}

func SphereTouchesSegment(center Point, radius int32, from, to Point) bool {
	if from == to {
		return center.Near(from, radius)
	}
	line, offset := to.Sub(from), center.Sub(from)
	dx, dy, dz := float64(line.X), float64(line.Y), float64(line.Z)
	cx, cy, cz := float64(offset.X), float64(offset.Y), float64(offset.Z)
	fraction := max(0, min(1, (dx*cx+dy*cy+dz*cz)/(dx*dx+dy*dy+dz*dz)))
	x, y, z := cx-fraction*dx, cy-fraction*dy, cz-fraction*dz
	return x*x+y*y+z*z <= float64(radius)*float64(radius)
}

type Box struct {
	Min Point `json:"min"`
	Max Point `json:"max"`
}

type Cylinder struct {
	Radius int32 `json:"radius"`
	Height int32 `json:"height"`
}

func (c Cylinder) Bounds(feet Point) Box {
	return Box{Min: feet.Add(Point{-c.Radius, 0, -c.Radius}), Max: feet.Add(Point{c.Radius, c.Height, c.Radius})}
}

// CoordinateLimit also bounds cross products in the native swept-region query.
const CoordinateLimit int32 = 4_000_000

func (b Box) Valid() bool {
	return b.Min.X >= -CoordinateLimit && b.Max.X <= CoordinateLimit &&
		b.Min.Y >= -CoordinateLimit && b.Max.Y <= CoordinateLimit &&
		b.Min.Z >= -CoordinateLimit && b.Max.Z <= CoordinateLimit &&
		b.Min.X < b.Max.X && b.Min.Y < b.Max.Y && b.Min.Z < b.Max.Z
}

func (b Box) Contains(p Point) bool {
	return p.X >= b.Min.X && p.X <= b.Max.X && p.Y >= b.Min.Y && p.Y <= b.Max.Y && p.Z >= b.Min.Z && p.Z <= b.Max.Z
}

func (b Box) ContainsHalfOpen(p Point) bool {
	return p.X >= b.Min.X && p.X < b.Max.X && p.Y >= b.Min.Y && p.Y < b.Max.Y && p.Z >= b.Min.Z && p.Z < b.Max.Z
}

func (b Box) ContainsBox(other Box) bool { return b.Contains(other.Min) && b.Contains(other.Max) }

func (b Box) Intersects(other Box) bool {
	return b.Min.X <= other.Max.X && b.Max.X >= other.Min.X &&
		b.Min.Y <= other.Max.Y && b.Max.Y >= other.Min.Y &&
		b.Min.Z <= other.Max.Z && b.Max.Z >= other.Min.Z
}

func (b Box) Crosses(from, to Point) bool {
	_, _, hit := b.SegmentInterval(from, to)
	return hit
}

func (b Box) SegmentInterval(from, to Point) (entry, exit float64, hit bool) {
	low, high := 0.0, 1.0
	for _, axis := range [][4]int32{{from.X, to.X, b.Min.X, b.Max.X}, {from.Y, to.Y, b.Min.Y, b.Max.Y}, {from.Z, to.Z, b.Min.Z, b.Max.Z}} {
		start, end, lower, upper := float64(axis[0]), float64(axis[1]), float64(axis[2]), float64(axis[3])
		if start == end {
			if start < lower || start > upper {
				return 0, 0, false
			}
			continue
		}
		a, z := (lower-start)/(end-start), (upper-start)/(end-start)
		low, high = max(low, min(a, z)), min(high, max(a, z))
		if low > high {
			return 0, 0, false
		}
	}
	return low, high, true
}

// SegmentEntry resolves the first contact with a standing cylinder, including
// its top and bottom. The broad phase can use Bounds before this narrow test.
func (c Cylinder) SegmentEntry(feet, from, to Point) (float64, bool) {
	entry, _, hit := c.segmentInterval(feet, from, to)
	return entry, hit
}

func (c Cylinder) segmentInterval(feet, from, to Point) (float64, float64, bool) {
	entry, exit, inside := c.Bounds(feet).SegmentInterval(from, to)
	if !inside {
		return 0, 0, false
	}
	x, z := int64(from.X)-int64(feet.X), int64(from.Z)-int64(feet.Z)
	dx, dz := int64(to.X)-int64(from.X), int64(to.Z)-int64(from.Z)
	radius := int64(c.Radius)
	a := float64(dx*dx + dz*dz)
	offset := float64(x*x + z*z - radius*radius)
	if a == 0 {
		return entry, exit, offset <= 0
	}
	b := float64(x*dx + z*dz)
	// Round each product before subtraction so FMA availability cannot
	// change which side of a tangency a replay sees.
	discriminant := float64(b*b) - float64(a*offset)
	if discriminant < 0 {
		return 0, 0, false
	}
	root := math.Sqrt(discriminant)
	entry, exit = max(entry, (-b-root)/a), min(exit, (-b+root)/a)
	return entry, exit, entry <= exit
}

// SweepCylinder finds the contact interval as the box translates by delta.
func (b Box) SweepCylinder(delta, feet Point, body Cylinder) (entry, exit float64, hit bool) {
	// In the box's frame the target center moves along the opposite path.
	// The vertical interval and rounded rectangle give its exact contact volume.
	to := feet.Sub(delta)
	b.Min.Y -= body.Height
	if !b.Expand(body.Radius, 0, body.Radius).Crosses(feet, to) {
		return 0, 0, false
	}
	add := func(first, last float64, inside bool) {
		if inside {
			entry, exit, hit = min(entry, first), max(exit, last), true
		}
	}
	entry = 1
	add(b.Expand(body.Radius, 0, 0).SegmentInterval(feet, to))
	add(b.Expand(0, 0, body.Radius).SegmentInterval(feet, to))
	corner := Cylinder{Radius: body.Radius, Height: b.Max.Y - b.Min.Y}
	for _, x := range [2]int32{b.Min.X, b.Max.X} {
		for _, z := range [2]int32{b.Min.Z, b.Max.Z} {
			add(corner.segmentInterval(Point{X: x, Y: b.Min.Y, Z: z}, feet, to))
		}
	}
	return entry, exit, hit
}

func Between(a, b Point) Box {
	return Box{Min: Point{min(a.X, b.X), min(a.Y, b.Y), min(a.Z, b.Z)}, Max: Point{max(a.X, b.X), max(a.Y, b.Y), max(a.Z, b.Z)}}
}

func (b Box) Union(other Box) Box {
	return Box{Min: Between(b.Min, other.Min).Min, Max: Between(b.Max, other.Max).Max}
}

func (b Box) Intersection(other Box) Box {
	return Box{
		Min: Point{max(b.Min.X, other.Min.X), max(b.Min.Y, other.Min.Y), max(b.Min.Z, other.Min.Z)},
		Max: Point{min(b.Max.X, other.Max.X), min(b.Max.Y, other.Max.Y), min(b.Max.Z, other.Max.Z)},
	}
}

func (b Box) Expand(x, y, z int32) Box {
	padding := Point{x, y, z}
	return Box{Min: b.Min.Sub(padding), Max: b.Max.Add(padding)}
}

func (b Box) Translate(by Point) Box { return Box{Min: b.Min.Add(by), Max: b.Max.Add(by)} }
