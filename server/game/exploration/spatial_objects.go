package exploration

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type worldObjectIndex struct {
	objects map[string]WorldObject
	ids     map[string]string
	cells   map[netcode.ChunkID][]WorldObject
	doors   []WorldObject
	cost    netcode.RegionUpdateCost
}

// The spatial map publishes immutable placements in its map description. The
// shared state graph carries changes by mechanism key, as it does for planar maps.
type MechanismLocation struct {
	Key      string        `json:"key"`
	Position spatial.Point `json:"position"`
}

func (m Layout) mechanismLocations() []MechanismLocation {
	locations := make([]MechanismLocation, 0, len(m.WorldObjects))
	for _, object := range m.WorldObjects {
		locations = append(locations, MechanismLocation{Key: object.Key, Position: object.SpatialPoint()})
	}
	return locations
}

func (m *Layout) indexSpatialObjects() error {
	index := worldObjectIndex{objects: make(map[string]WorldObject, len(m.WorldObjects)),
		ids: make(map[string]string, len(m.WorldObjects)), cells: make(map[netcode.ChunkID][]WorldObject)}
	ordered := slices.Clone(m.WorldObjects)
	slices.SortFunc(ordered, func(a, b WorldObject) int { return cmp.Compare(a.Key, b.Key) })
	grid := m.InterestGrid()
	for i, object := range ordered {
		point := object.SpatialPoint()
		if _, duplicate := index.objects[object.Key]; duplicate || !validWorldObject(object) ||
			!m.Spatial.ValidPosition(point) || object.OpensDoor != nil {
			return fmt.Errorf("invalid or duplicate spatial mechanism %q in %q", object.Key, m.Key)
		}
		if box := object.OpensVolume; box != nil {
			if !box.Valid() || !m.Spatial.Bounds.ContainsBox(*box) || box.Intersects(m.Spatial.Body.Bounds(point)) ||
				box.Intersects(m.Spatial.Body.Bounds(m.Spatial.Camp)) {
				return fmt.Errorf("invalid closed volume for spatial mechanism %q in %q", object.Key, m.Key)
			}
			index.doors = append(index.doors, object)
		}
		id := "m" + strconv.FormatInt(int64(i), 36)
		space := m.WorldObjectSpace(object)
		cost, err := worldObjectRecordCost(object, id, space)
		if err != nil {
			return err
		}
		index.cost.Records += cost.Records
		index.cost.Bytes += cost.Bytes
		index.objects[object.Key], index.ids[object.Key] = object, id
		cell := grid.ChunkAt(space, point.X, point.Z)
		index.cells[cell] = append(index.cells[cell], object)
	}
	m.spatialObjects = index
	return nil
}

func (m Layout) HasSpatialDoors() bool { return len(m.spatialObjects.doors) != 0 }

func (m Layout) WorldObjectSpace(object WorldObject) uint32 {
	return m.Spatial.Simulation.SpaceAt(object.SpatialPoint())
}

func (m Layout) WorldObjectGraphID(key string) string { return m.spatialObjects.ids[key] }

func (m Layout) ForEachWorldObject(cell netcode.ChunkID, visit func(WorldObject)) {
	for _, object := range m.spatialObjects.cells[cell] {
		visit(object)
	}
}
