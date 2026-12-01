package exploration

import (
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func (m *Layout) prepareSpatial() error {
	if !validKey(m.Key) || !validLabel(m.Name) || m.Capacity < 1 || m.Capacity > netcode.MaxRoomPlayers ||
		m.Parent != "" || len(m.Portals)+len(m.Guards)+len(m.Blockers)+len(m.WorldObjects)+len(m.CollectionNodes)+
		len(m.CriticalEncounters)+len(m.CollisionLayers)+len(m.CollisionTransitions)+len(m.RangedSkills) != 0 || m.Drop != nil {
		return fmt.Errorf("invalid spatial exploration layout %q", m.Key)
	}
	if err := m.InterestGrid().Validate(); err != nil {
		return fmt.Errorf("spatial exploration layout %q: %w", m.Key, err)
	}
	def := m.Spatial
	if err := def.Validate(); err != nil {
		return fmt.Errorf("spatial exploration layout %q: %w", m.Key, err)
	}
	m.Bounds = Rect{
		Min: Point{X: def.Bounds.Min.X, Z: def.Bounds.Min.Z},
		Max: Point{X: def.Bounds.Max.X, Z: def.Bounds.Max.Z},
	}
	m.Camp = Point{X: def.Camp.X, Z: def.Camp.Z}
	m.spatialRevision = def.Revision()
	return nil
}

type SceneIndex struct {
	Revision string                     `json:"revision"`
	Terrain  spatial.TerrainPolicy      `json:"terrain"`
	Chunks   []spatial.ChunkDescription `json:"chunks"`
	Areas    []spatial.AreaDescription  `json:"areas"`
	Links    []spatial.PrefetchLink     `json:"prefetch_links"`
}

func (m *Layout) SceneIndex(revision string) (SceneIndex, bool) {
	if m.Spatial == nil || m.spatialRevision == "" || revision != m.spatialRevision {
		return SceneIndex{}, false
	}
	index := SceneIndex{Revision: revision, Terrain: m.Spatial.Terrain,
		Chunks: make([]spatial.ChunkDescription, len(m.Spatial.Chunks)),
		Areas:  make([]spatial.AreaDescription, len(m.Spatial.Areas)), Links: make([]spatial.PrefetchLink, len(m.Spatial.Links))}
	for i, chunk := range m.Spatial.Chunks {
		index.Chunks[i] = chunk.ChunkDescription
	}
	for i, area := range m.Spatial.Areas {
		index.Areas[i] = area.AreaDescription
	}
	for i, link := range m.Spatial.Links {
		link.Chunks = slices.Clone(link.Chunks)
		index.Links[i] = link
	}
	return index, true
}

func (m *Layout) SpatialActorsVisible(viewer, other netcode.ActorState) bool {
	return viewer.Space == other.Space && m.Spatial.Network.Includes(
		spatial.Point{X: viewer.X, Y: viewer.Y, Z: viewer.Z}, spatial.Point{X: other.X, Y: other.Y, Z: other.Z})
}
