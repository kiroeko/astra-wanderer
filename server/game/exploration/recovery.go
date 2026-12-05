package exploration

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const RevivalPassageKey = ".revive"

type RevivalPoint struct {
	Key       string `json:"key"`
	Position  Point  `json:"position"`
	Height    int32  `json:"height,omitempty"`
	Radius    int32  `json:"radius"`
	Automatic bool   `json:"automatic,omitempty"`
	Hidden    bool   `json:"hidden,omitempty"`
}

func (point RevivalPoint) SpatialPoint() spatial.Point {
	return spatial.Point{X: point.Position.X, Y: point.Height, Z: point.Position.Z}
}

type MonsterExclusionZone struct {
	Position Point `json:"position"`
	Height   int32 `json:"height,omitempty"`
	Radius   int32 `json:"radius"`
}

type RecoveryHazard struct {
	Cause  string      `json:"cause"`
	Bounds spatial.Box `json:"bounds"`
}

func (m *Layout) AccidentAt(position spatial.Point) string {
	for _, hazard := range m.RecoveryHazards {
		if hazard.Bounds.Contains(position) {
			return hazard.Cause
		}
	}
	return ""
}

func (m *Layout) validateRecoveryHazards() error {
	if len(m.RecoveryHazards) > 128 || m.Home && len(m.RecoveryHazards) != 0 {
		return fmt.Errorf("invalid recovery hazard count in %q", m.Key)
	}
	for _, hazard := range m.RecoveryHazards {
		bounds := hazard.Bounds
		if (hazard.Cause != "fall" && hazard.Cause != "drown") || !bounds.Valid() {
			return fmt.Errorf("invalid recovery hazard in %q", m.Key)
		}
		if m.Spatial != nil {
			if !m.Spatial.Bounds.ContainsBox(bounds) {
				return fmt.Errorf("recovery hazard outside %q", m.Key)
			}
		} else if bounds.Min.Y > 0 || bounds.Max.Y < 0 ||
			!m.Bounds.Contains(Point{X: bounds.Min.X, Z: bounds.Min.Z}) ||
			!m.Bounds.Contains(Point{X: bounds.Max.X, Z: bounds.Max.Z}) {
			return fmt.Errorf("recovery hazard outside %q", m.Key)
		}
	}
	if m.AccidentAt(m.StartPosition()) != "" {
		return fmt.Errorf("start inside a recovery hazard in %q", m.Key)
	}
	for _, point := range m.RevivalPoints {
		if m.AccidentAt(point.SpatialPoint()) != "" {
			return fmt.Errorf("revival beacon inside a recovery hazard in %q", m.Key)
		}
	}
	return nil
}

func (zone MonsterExclusionZone) SpatialPoint() spatial.Point {
	return spatial.Point{X: zone.Position.X, Y: zone.Height, Z: zone.Position.Z}
}

func (point RevivalPoint) Unlocked(unlocks map[string]time.Time) bool {
	return point.Automatic || !unlocks[point.Key].IsZero()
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

func (m *Layout) publicRevivalPoints() []RevivalPoint {
	var points []RevivalPoint
	for _, point := range m.RevivalPoints {
		if !point.Hidden {
			points = append(points, point)
		}
	}
	return points
}

func (m *Layout) RevivalAt(position Point, unlocks map[string]time.Time) (RevivalPoint, bool) {
	var nearest RevivalPoint
	var distance int64
	for _, point := range m.RevivalPoints {
		if point.Unlocked(unlocks) && point.Nearby(position) {
			x, z := int64(point.Position.X)-int64(position.X), int64(point.Position.Z)-int64(position.Z)
			if d := x*x + z*z; nearest.Key == "" || d < distance {
				nearest, distance = point, d
			}
		}
	}
	return nearest, nearest.Key != ""
}

func (m *Layout) RevivalAtSpatial(position spatial.Point, space uint32, opened map[string]bool, unlocks map[string]time.Time) (RevivalPoint, bool) {
	var nearest RevivalPoint
	var distance int64
	for _, point := range m.RevivalPoints {
		center := point.SpatialPoint()
		if !point.Unlocked(unlocks) || !m.Spatial.CanInteract(position, center, space, point.Radius) || !m.SpatialInteractionClear(position, center, opened) {
			continue
		}
		delta := position.Sub(center)
		if d := int64(delta.X)*int64(delta.X) + int64(delta.Y)*int64(delta.Y) + int64(delta.Z)*int64(delta.Z); nearest.Key == "" || d < distance {
			nearest, distance = point, d
		}
	}
	return nearest, nearest.Key != ""
}

func (m *Layout) MonsterExcluded(position spatial.Point, space uint32, unlocks map[string]time.Time) bool {
	return m.MonsterExclusionTouches(position, position, space, unlocks)
}

func (m *Layout) MonsterExclusionTouches(from, to spatial.Point, space uint32, unlocks map[string]time.Time) bool {
	inZone := func(center spatial.Point, radius int32) bool {
		return m.Spatial.Simulation.SpaceAt(center) == space && spatial.SphereTouchesSegment(center, radius, from, to)
	}
	return slices.ContainsFunc(m.MonsterExclusionZones, func(zone MonsterExclusionZone) bool {
		return inZone(zone.SpatialPoint(), zone.Radius)
	}) || slices.ContainsFunc(m.RevivalPoints, func(point RevivalPoint) bool {
		return point.Unlocked(unlocks) && inZone(point.SpatialPoint(), point.Radius)
	})
}

func (m *Layout) MonsterExcludedPlanar(position Point, unlocks map[string]time.Time) bool {
	_, protected := m.RevivalAt(position, unlocks)
	return protected || slices.ContainsFunc(m.MonsterExclusionZones, func(zone MonsterExclusionZone) bool {
		return (RevivalPoint{Position: zone.Position, Radius: zone.Radius}).Nearby(position)
	})
}

func (m *Layout) StartPosition() spatial.Point {
	if m.Spatial != nil {
		return m.Spatial.Camp
	}
	start := m.Camp
	if m.PlayerStart != nil {
		start = *m.PlayerStart
	}
	return spatial.Point{X: start.X, Z: start.Z}
}

func (m *Layout) StartingBeacon() (RevivalPoint, bool) {
	start := m.StartPosition()
	for _, point := range m.RevivalPoints {
		if point.Automatic && point.Hidden && point.SpatialPoint() == start {
			return point, true
		}
	}
	return RevivalPoint{}, false
}

// WithStartingBeacon installs the system beacon for a permanent world start.
func (m Layout) WithStartingBeacon() (Layout, error) {
	if _, found := m.StartingBeacon(); found {
		return m, nil
	}
	start := m.StartPosition()
	m.RevivalPoints = append(slices.Clone(m.RevivalPoints), RevivalPoint{Key: "world-start", Automatic: true, Hidden: true,
		Position: Point{X: start.X, Z: start.Z}, Height: start.Y, Radius: 150})
	if m.Spatial != nil {
		return m, m.validateSpatialRecovery()
	}
	catalog, err := m.CollisionCatalog()
	if err != nil {
		return Layout{}, err
	}
	return m, m.validateRecovery(catalog)
}

type RevivalUnlocks map[string]map[string]time.Time

const revivalUnlocksField = "revival_unlocked"

func ReadRevivalUnlocks(state []byte) (RevivalUnlocks, error) {
	var doc struct {
		Unlocks RevivalUnlocks `json:"revival_unlocked"`
	}
	if err := json.Unmarshal(state, &doc); err != nil {
		return nil, fmt.Errorf("decode revival unlocks: %w", err)
	}
	for mode, points := range doc.Unlocks {
		if !validKey(mode) || len(points) > 128 || points == nil {
			return nil, fmt.Errorf("invalid revival unlock map %q", mode)
		}
		for point, at := range points {
			if !validKey(point) || at.IsZero() {
				return nil, fmt.Errorf("invalid revival unlock %q", point)
			}
		}
	}
	return doc.Unlocks, nil
}

// UnlockRevivalPoint changes only the named beacon. Arrival recency belongs to
// the individual player and is stored independently of this world fact.
func UnlockRevivalPoint(state json.RawMessage, mode, point string, at time.Time) (json.RawMessage, error) {
	unlocks, err := ReadRevivalUnlocks(state)
	if err != nil {
		return nil, err
	}
	if !unlocks[mode][point].IsZero() {
		return nil, nil
	}
	if unlocks == nil {
		unlocks = make(RevivalUnlocks)
	}
	if unlocks[mode] == nil {
		unlocks[mode] = make(map[string]time.Time)
	}
	unlocks[mode][point] = at.UTC()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(state, &fields); err != nil || fields == nil {
		return nil, fmt.Errorf("invalid personal world document")
	}
	fields[revivalUnlocksField], err = json.Marshal(unlocks)
	if err != nil {
		return nil, err
	}
	return json.Marshal(fields)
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
	return validKey(point.Key) && validProtectionRadius(point.Radius)
}

func validProtectionRadius(radius int32) bool { return radius >= 1 && radius <= 5000 }

func (m *Layout) validateSpatialRecovery() error {
	if len(m.SpatialSafeReturns) > 128 || len(m.RevivalPoints)+len(m.MonsterExclusionZones) > 128 {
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
	for _, zone := range m.MonsterExclusionZones {
		center := zone.SpatialPoint()
		if !validProtectionRadius(zone.Radius) || !m.Spatial.Bounds.Contains(center) {
			return fmt.Errorf("invalid spatial monster exclusion zone in %q", m.Key)
		}
		for _, region := range m.Spatial.Simulation.Regions {
			for _, guard := range region.Guards {
				if guard.Position.Near(center, zone.Radius) && m.Spatial.Simulation.SpaceAt(guard.Position) == m.Spatial.Simulation.SpaceAt(center) {
					return fmt.Errorf("spatial monster exclusion zone contains a guard spawn in %q", m.Key)
				}
			}
		}
	}
	return m.validateRecoveryHazards()
}

func (m *Layout) validateRecovery(collision *CollisionCatalog) error {
	if len(m.SafeReturns) > 128 || len(m.RevivalPoints)+len(m.MonsterExclusionZones) > 128 {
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
	for _, zone := range m.MonsterExclusionZones {
		if !validProtectionRadius(zone.Radius) || zone.Height != 0 || !m.Bounds.Contains(zone.Position) {
			return fmt.Errorf("invalid monster exclusion zone in %q", m.Key)
		}
		for _, spawn := range m.Guards {
			if (RevivalPoint{Position: zone.Position, Radius: zone.Radius}).Nearby(spawn) {
				return fmt.Errorf("monster exclusion zone contains a guard spawn in %q", m.Key)
			}
		}
	}
	return m.validateRecoveryHazards()
}
