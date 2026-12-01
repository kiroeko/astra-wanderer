package exploration

import "fmt"

const RevivalPassageKey = ".revive"

type RevivalPoint struct {
	Key       string           `json:"key"`
	Position  Point            `json:"position"`
	Radius    int32            `json:"radius"`
	Automatic bool             `json:"automatic,omitempty"`
	Recovery  *RevivalRecovery `json:"recovery,omitempty"`
}

type RevivalRecovery struct {
	FirstLevelPercent uint32 `json:"first_level_percent"`
	PerLevelPercent   uint32 `json:"per_level_percent"`
}

func (point RevivalPoint) RecoveryAmount(maximum int32, worldLevel uint32) int32 {
	rule := RevivalRecovery{FirstLevelPercent: 10, PerLevelPercent: 2}
	if point.Recovery != nil {
		rule = *point.Recovery
	}
	percent := min(100, rule.FirstLevelPercent+(max(1, worldLevel)-1)*rule.PerLevelPercent)
	return max(1, int32((int64(maximum)*int64(percent)+99)/100))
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

func (m *Layout) RevivalAt(position Point) (RevivalPoint, bool) {
	var nearest RevivalPoint
	var distance int64
	for _, point := range m.RevivalPoints {
		if point.Nearby(position) {
			x, z := int64(point.Position.X)-int64(position.X), int64(point.Position.Z)-int64(position.Z)
			if d := x*x + z*z; nearest.Key == "" || d < distance {
				nearest, distance = point, d
			}
		}
	}
	return nearest, nearest.Key != ""
}

func (m *Layout) UsesWorldRank() bool {
	return m.EncounterScaling != nil || len(m.RevivalPoints) != 0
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
		if rule := point.Recovery; rule != nil && (rule.FirstLevelPercent == 0 || rule.FirstLevelPercent > 100 || rule.PerLevelPercent > 100) {
			return fmt.Errorf("invalid revival recovery at %q in %q", point.Key, m.Key)
		}
		for _, spawn := range m.Guards {
			if point.Nearby(spawn) {
				return fmt.Errorf("revival point %q contains a guard spawn in %q", point.Key, m.Key)
			}
		}
		seen[point.Key] = true
	}
	return nil
}
