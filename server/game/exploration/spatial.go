package exploration

import (
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// PrepareSpatial compiles static indexes for a map or a replay's room data.
func (m *Layout) PrepareSpatial() error {
	if !validKey(m.Key) || !validLabel(m.Name) || m.Capacity < 1 || m.Capacity > netcode.MaxRoomPlayers ||
		m.Spatial == nil || m.Furnishing != nil || m.Home || len(m.AffinityDevices) != 0 || m.PlayerStart != nil ||
		len(m.SafeReturns)+len(m.Guards)+len(m.Blockers)+
			len(m.CriticalEncounters)+len(m.CollisionLayers)+len(m.CollisionTransitions) != 0 ||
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
	if err := m.indexSpatialObjects(); err != nil {
		return err
	}
	portals := make(map[string]int, len(m.Portals))
	for i, portal := range m.Portals {
		if _, duplicate := portals[portal.Key]; duplicate || !validKey(portal.Key) || !validLabel(portal.Name) ||
			!validKey(portal.Destination) || portal.Radius < 1 || portal.Radius > 3_000 ||
			!m.SpatialLandingClear(portal.SpatialPoint(), nil) {
			return fmt.Errorf("invalid portal %q in %q", portal.Key, m.Key)
		}
		portals[portal.Key] = i
	}
	m.portalIndex = portals
	m.RangedSkills = m.ProjectileSkills()
	if err := m.CheckSpatialProjectileCapacity(m.Capacity); err != nil {
		return err
	}
	if err := m.validateSpatialRecovery(); err != nil {
		return err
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
	if err := m.validateGuardAffinity(); err != nil {
		return err
	}
	if err := m.validateGuardSpawnRules(); err != nil {
		return err
	}
	collections, err := buildCollectionIndex(m.CollectionNodes, m.InterestGrid(), func(node CollectionNode) (uint32, bool) {
		point := node.SpatialPoint()
		return def.Simulation.SpaceAt(point), def.ValidPosition(point)
	}, func(key string) bool {
		_, found := m.spatialObjects.objects[key]
		return found
	})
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

func (m Layout) validPortalArrival(p Portal) bool {
	if m.Spatial == nil {
		return p.ArrivalHeight == 0 && m.Walkable(p.Arrival)
	}
	return m.SpatialLandingClear(spatial.Point{X: p.Arrival.X, Y: p.ArrivalHeight, Z: p.Arrival.Z}, nil)
}

// SpatialLandingClear checks only authored gameplay volumes. Vault keys are
// seat-local. They do not authorize a saved position in a newly admitted seat.
func (m Layout) SpatialLandingClear(point spatial.Point, opened map[string]bool) bool {
	if !m.Spatial.ValidPosition(point) {
		return false
	}
	body := m.Spatial.Body.Bounds(point)
	for _, vault := range m.Spatial.Vaults {
		if vault.Volume.Intersects(body) {
			return false
		}
	}
	for _, door := range m.spatialObjects.doors {
		if !opened[door.Key] && door.OpensVolume.Intersects(body) {
			return false
		}
	}
	return true
}

func (m Layout) SpatialInteractionClear(from, to spatial.Point, opened map[string]bool) bool {
	for _, door := range m.spatialObjects.doors {
		if !opened[door.Key] && door.OpensVolume.Crosses(from, to) {
			return false
		}
	}
	return true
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
	return m.Dungeon == nil && (m.UsesWorldRank() || m.HasWorldLoot() || m.TracksGuardDefeats())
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
