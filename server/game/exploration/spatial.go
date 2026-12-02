package exploration

import (
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func (m *Layout) prepareSpatial() error {
	if !validKey(m.Key) || !validLabel(m.Name) || m.Capacity < 1 || m.Capacity > netcode.MaxRoomPlayers ||
		m.Parent != "" || m.Furnishing != nil || len(m.Portals)+len(m.Guards)+len(m.Blockers)+len(m.WorldObjects)+
		len(m.CriticalEncounters)+len(m.CollisionLayers)+len(m.CollisionTransitions)+len(m.RangedSkills) != 0 ||
		!validGuardDrop(m.Drop) || m.DropAudience != "" {
		return fmt.Errorf("invalid spatial exploration layout %q", m.Key)
	}
	if err := m.InterestGrid().Validate(); err != nil {
		return fmt.Errorf("spatial exploration layout %q: %w", m.Key, err)
	}
	def := m.Spatial
	if err := def.Validate(); err != nil {
		return fmt.Errorf("spatial exploration layout %q: %w", m.Key, err)
	}
	if err := m.validateWorldLoot(); err != nil {
		return err
	}
	if m.EncounterScaling != nil {
		if err := m.EncounterScaling.Validate(); err != nil {
			return err
		}
	}
	if m.OrdinaryGuardRespawnSeconds > MaxGuardRefreshSeconds {
		return fmt.Errorf("spatial map %q ordinary_guard_respawn_seconds exceeds one day", m.Key)
	}
	if err := m.validateGuardSpawnKeys(); err != nil {
		return err
	}
	collections, err := buildCollectionIndex(m.CollectionNodes, m.InterestGrid(), func(node CollectionNode) (uint32, bool) {
		point := node.SpatialPoint()
		return def.Simulation.SpaceAt(point), def.ValidPosition(point)
	}, nil)
	if err != nil {
		return err
	}
	m.spatialCollections = collections
	m.Bounds = Rect{
		Min: Point{X: def.Bounds.Min.X, Z: def.Bounds.Min.Z},
		Max: Point{X: def.Bounds.Max.X, Z: def.Bounds.Max.Z},
	}
	m.Camp = Point{X: def.Camp.X, Z: def.Camp.Z}
	m.spatialRevision = def.Revision()
	return nil
}

type SceneIndex struct {
	Revision      string                    `json:"revision"`
	Terrain       spatial.TerrainPolicy     `json:"terrain"`
	Chunks        []spatial.SceneChunk      `json:"chunks"`
	Areas         []spatial.AreaDescription `json:"areas"`
	PrefetchLinks []spatial.RegionLink      `json:"prefetch_links"`
}

func (m Layout) UsesSpatialFormation() bool {
	return m.Spatial != nil && (m.SpatialCampaign || m.Dungeon != nil)
}

func (m *Layout) PublishesSpatialGuardDefeats() bool {
	return m.Dungeon == nil && (m.UsesWorldRank() || m.HasWorldLoot() || m.OrdinaryGuardRespawnSeconds != 0)
}

func (m *Layout) SceneIndex(revision string) (SceneIndex, bool) {
	if m.Spatial == nil || m.spatialRevision == "" || revision != m.spatialRevision {
		return SceneIndex{}, false
	}
	terrain := m.Spatial.Terrain
	index := SceneIndex{Revision: revision, Terrain: terrain.TerrainPolicy,
		Chunks: slices.Clone(terrain.Chunks), Areas: append([]spatial.AreaDescription{}, terrain.Areas...),
		PrefetchLinks: make([]spatial.RegionLink, len(terrain.PrefetchLinks))}
	for i, link := range terrain.PrefetchLinks {
		link.Targets = slices.Clone(link.Targets)
		index.PrefetchLinks[i] = link
	}
	return index, true
}

func (m *Layout) SpatialActorsVisible(viewer, other netcode.ActorState) bool {
	return viewer.Space == other.Space && m.Spatial.Network.Includes(
		spatial.Point{X: viewer.X, Y: viewer.Y, Z: viewer.Z}, spatial.Point{X: other.X, Y: other.Y, Z: other.Z})
}
