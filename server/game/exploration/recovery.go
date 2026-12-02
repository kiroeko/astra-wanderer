package exploration

import (
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const RevivalPassageKey = ".revive"

type RevivalPoint struct {
	Key       string           `json:"key"`
	Position  Point            `json:"position"`
	Height    int32            `json:"height,omitempty"`
	Radius    int32            `json:"radius"`
	Automatic bool             `json:"automatic,omitempty"`
	Recovery  *RevivalRecovery `json:"recovery,omitempty"`
}

func (point RevivalPoint) SpatialPoint() spatial.Point {
	return spatial.Point{X: point.Position.X, Y: point.Height, Z: point.Position.Z}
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

func (m *Layout) RevivalAtSpatial(position spatial.Point, space uint32, opened map[string]bool) (RevivalPoint, bool) {
	var nearest RevivalPoint
	var distance int64
	for _, point := range m.RevivalPoints {
		center := point.SpatialPoint()
		if !m.Spatial.CanInteract(position, center, space, point.Radius) || !m.SpatialInteractionClear(position, center, opened) {
			continue
		}
		delta := position.Sub(center)
		if d := int64(delta.X)*int64(delta.X) + int64(delta.Y)*int64(delta.Y) + int64(delta.Z)*int64(delta.Z); nearest.Key == "" || d < distance {
			nearest, distance = point, d
		}
	}
	return nearest, nearest.Key != ""
}

func (m *Layout) CanTouchBeacon(point RevivalPoint, actor netcode.ActorState) bool {
	if m.Spatial != nil {
		return m.Spatial.CanInteract(spatial.Point{X: actor.X, Y: actor.Y, Z: actor.Z}, point.SpatialPoint(), actor.Space, point.Radius)
	}
	return point.Nearby(Point{X: actor.X, Z: actor.Z})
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

func (m *Layout) SafeToReturnSpatial(position spatial.Point) bool {
	return slices.ContainsFunc(m.SpatialSafeReturns, func(area spatial.Box) bool { return area.Contains(position) }) &&
		m.SpatialLandingClear(position, nil)
}

func validRevivalPoint(point RevivalPoint) bool {
	rule := point.Recovery
	return validKey(point.Key) && point.Radius >= 1 && point.Radius <= 5000 &&
		(rule == nil || rule.FirstLevelPercent >= 1 && rule.FirstLevelPercent <= 100 && rule.PerLevelPercent <= 100)
}

func (m *Layout) validateSpatialRecovery() error {
	if len(m.SpatialSafeReturns) > 128 || len(m.RevivalPoints) > 128 {
		return fmt.Errorf("too many return or revival points in %q", m.Key)
	}
	for _, area := range m.SpatialSafeReturns {
		if !area.Valid() || !m.Spatial.Bounds.ContainsBox(area) {
			return fmt.Errorf("invalid spatial return area in %q", m.Key)
		}
	}
	seen := make(map[string]bool, len(m.RevivalPoints))
	for _, point := range m.RevivalPoints {
		center := point.SpatialPoint()
		if !validRevivalPoint(point) || seen[point.Key] || !m.SpatialLandingClear(center, nil) {
			return fmt.Errorf("invalid spatial revival point %q in %q", point.Key, m.Key)
		}
		space := m.Spatial.Simulation.SpaceAt(center)
		for _, region := range m.Spatial.Simulation.Regions {
			for _, guard := range region.Guards {
				if guard.Position.Near(center, point.Radius) && m.Spatial.Simulation.SpaceAt(guard.Position) == space {
					return fmt.Errorf("spatial revival point %q contains a guard spawn in %q", point.Key, m.Key)
				}
			}
		}
		seen[point.Key] = true
	}
	return nil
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
		if !validRevivalPoint(point) || seen[point.Key] || point.Height != 0 || !collision.Walkable(0, point.Position) {
			return fmt.Errorf("invalid revival point %q in %q", point.Key, m.Key)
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
