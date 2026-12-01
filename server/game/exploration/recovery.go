package exploration

import "fmt"

type RevivalPoint struct {
	Key      string `json:"key"`
	Position Point  `json:"position"`
	Radius   int32  `json:"radius"`
}

func (point RevivalPoint) Nearby(position Point) bool {
	x := int64(position.X) - int64(point.Position.X)
	z := int64(position.Z) - int64(point.Position.Z)
	radius := int64(point.Radius)
	return x >= -radius && x <= radius && z >= -radius && z <= radius && x*x+z*z <= radius*radius
}

func (m *Layout) Revival(key string) (RevivalPoint, bool) {
	for _, point := range m.RevivalPoints {
		if point.Key == key {
			return point, true
		}
	}
	return RevivalPoint{}, false
}

func (m *Layout) SafeToReturn(position Point) bool {
	for _, area := range m.SafeReturns {
		if area.Contains(position) && m.Walkable(position) {
			return true
		}
	}
	return false
}

func (m *Layout) validateRecovery(collision *CollisionCatalog) error {
	if len(m.SafeReturns) > 128 || len(m.RevivalPoints) > 128 {
		return fmt.Errorf("too many return or revival points in %q", m.Key)
	}
	for _, area := range m.SafeReturns {
		if !area.valid() || !m.Bounds.Contains(area.Min) || !m.Bounds.Contains(area.Max) {
			return fmt.Errorf("invalid return area in %q", m.Key)
		}
	}
	seen := make(map[string]bool, len(m.RevivalPoints))
	for _, point := range m.RevivalPoints {
		if !validKey(point.Key) || seen[point.Key] || point.Radius < 1 || point.Radius > 5000 || !collision.Walkable(0, point.Position) {
			return fmt.Errorf("invalid revival point %q in %q", point.Key, m.Key)
		}
		seen[point.Key] = true
	}
	return nil
}
