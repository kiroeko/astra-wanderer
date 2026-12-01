// Package spatial defines game volumes in the shared simulation's coordinate system.
package spatial

// Point is measured in simulation units (1,000 units per meter).
type Point struct {
	X int32 `json:"x"`
	Y int32 `json:"y"`
	Z int32 `json:"z"`
}

func (p Point) Add(q Point) Point { return Point{p.X + q.X, p.Y + q.Y, p.Z + q.Z} }
func (p Point) Sub(q Point) Point { return Point{p.X - q.X, p.Y - q.Y, p.Z - q.Z} }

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

func Between(a, b Point) Box {
	return Box{Min: Point{min(a.X, b.X), min(a.Y, b.Y), min(a.Z, b.Z)}, Max: Point{max(a.X, b.X), max(a.Y, b.Y), max(a.Z, b.Z)}}
}

func (b Box) Union(other Box) Box {
	return Box{Min: Between(b.Min, other.Min).Min, Max: Between(b.Max, other.Max).Max}
}

func (b Box) Expand(x, y, z int32) Box {
	padding := Point{x, y, z}
	return Box{Min: b.Min.Sub(padding), Max: b.Max.Add(padding)}
}
