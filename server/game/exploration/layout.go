// Package exploration defines the authored data used by exploration rooms.
package exploration

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

//go:embed layouts.json
var defaultLayouts []byte

type Point = combat.SpawnPosition

type Rect struct {
	Min Point `json:"min"`
	Max Point `json:"max"`
}

func (r Rect) Contains(point Point) bool {
	return point.X >= r.Min.X && point.X <= r.Max.X && point.Z >= r.Min.Z && point.Z <= r.Max.Z
}

func (r Rect) valid() bool {
	const limit = 1_000_000
	return r.Min.X >= -limit && r.Max.X <= limit && r.Min.Z >= -limit && r.Max.Z <= limit &&
		r.Min.X < r.Max.X && r.Min.Z < r.Max.Z
}

type Portal struct {
	Key           string `json:"key"`
	Name          string `json:"name"`
	Position      Point  `json:"position"`
	Arrival       Point  `json:"arrival"`
	Height        int32  `json:"height,omitempty"`
	ArrivalHeight int32  `json:"arrival_height,omitempty"`
	Radius        int32  `json:"radius"`
	Destination   string `json:"destination"`
}

func (p Portal) SpatialPoint() spatial.Point {
	return spatial.Point{X: p.Position.X, Y: p.Height, Z: p.Position.Z}
}

type Drop struct {
	Item     string `json:"item"`
	Quantity int64  `json:"quantity"`
}

type Layout struct {
	ForbidCharacterSwitch       bool                              `json:"forbid_character_switch,omitempty"`
	Key                         string                            `json:"key"`
	Name                        string                            `json:"name"`
	Parent                      string                            `json:"parent,omitempty"`
	Home                        bool                              `json:"home,omitempty"`
	Furnishing                  *Furnishing                       `json:"furnishing,omitempty"`
	AffinityDevices             []AffinityDevice                  `json:"affinity_devices,omitempty"`
	Capacity                    int                               `json:"capacity"` // Authored default, or the effective value in room initial data.
	Bounds                      Rect                              `json:"bounds"`
	Camp                        Point                             `json:"camp"`
	PlayerStart                 *Point                            `json:"player_start,omitempty"`
	SafeReturns                 []Rect                            `json:"safe_returns,omitempty"`
	SpatialSafeReturns          []spatial.Box                     `json:"spatial_safe_returns,omitempty"`
	RevivalPoints               []RevivalPoint                    `json:"revival_points,omitempty"`
	MonsterExclusionZones       []MonsterExclusionZone            `json:"monster_exclusion_zones,omitempty"`
	RecoveryHazards             []RecoveryHazard                  `json:"recovery_hazards,omitempty"`
	Blockers                    []Rect                            `json:"blockers"`
	Guards                      []Point                           `json:"guards"`
	GuardSpawnKeys              []string                          `json:"guard_spawn_keys,omitempty"`
	GuardAffinityExperience     map[string]int64                  `json:"guard_affinity_experience,omitempty"`
	Dungeon                     *DungeonScenario                  `json:"dungeon,omitempty"` // compiled from the activity definition
	CriticalEncounters          []CriticalEncounter               `json:"critical_encounters,omitempty"`
	OrdinaryGuardRespawnSeconds uint32                            `json:"ordinary_guard_respawn_seconds,omitempty"`
	GuardSpawns                 map[string]GuardSpawnRule         `json:"guard_spawns,omitempty"`
	EncounterScaling            *EncounterScaling                 `json:"encounter_scaling,omitempty"`
	DetectionRange              int32                             `json:"detection_range"`
	Portals                     []Portal                          `json:"portals"`
	WorldObjects                []WorldObject                     `json:"world_objects,omitempty"`
	CollectionNodes             []CollectionNode                  `json:"collection_nodes,omitempty"`
	RecordGrid                  *netcode.RecordGrid               `json:"record_grid,omitempty"`
	CollisionIdleGrace          *uint32                           `json:"collision_idle_grace_ticks,omitempty"`
	Drop                        *Drop                             `json:"drop,omitempty"`
	DropAudience                string                            `json:"drop_audience,omitempty"`
	WorldLoot                   WorldLootTable                    `json:"world_loot,omitempty"`
	GuardLoot                   []GuardLootRule                   `json:"guard_loot,omitempty"`
	BossRewards                 []BossRewardRule                  `json:"boss_rewards,omitempty"`
	RangedSkills                RangedSkills                      `json:"ranged_skills,omitzero"`
	SkillEffects                map[uint32]string                 `json:"skill_effects,omitempty"`
	ResolvedSkillEffects        map[uint32]combat.CharacterEffect `json:"compiled_skill_effects,omitempty"`
	ProjectileFlightLimit       int                               `json:"compiled_projectile_flight_limit,omitempty"`
	CollisionLayers             []CollisionLayer                  `json:"collision_layers,omitempty"`
	CollisionTransitions        []CollisionTransition             `json:"collision_transitions,omitempty"`
	Spatial                     *spatial.Definition               `json:"spatial,omitempty"`
	SpatialCampaign             bool                              `json:"spatial_campaign,omitempty"` // compiled for a saved campaign map
	spatialCollections          collectionIndex
	spatialObjects              worldObjectIndex
	portalIndex                 map[string]int
	collision                   *CollisionCatalog
	spatialRevision             string
}

type MapView struct {
	Key                   string              `json:"key"`
	Revision              string              `json:"revision"`
	Name                  string              `json:"name"`
	Bounds                Rect                `json:"bounds"`
	Camp                  Point               `json:"camp"`
	Indoor                bool                `json:"indoor"`
	Home                  bool                `json:"home,omitempty"`
	FurnitureItems        []FurnitureType     `json:"furniture_items,omitempty"`
	AffinityDevices       []AffinityDevice    `json:"affinity_devices,omitempty"`
	RevivalPoints         []RevivalPoint      `json:"revival_points,omitempty"`
	CellSize              int32               `json:"cell_size"`
	PuzzleDoors           bool                `json:"puzzle_doors,omitempty"`
	PreviewGuardDrop      *GuardDropPreview   `json:"preview_guard_drop,omitempty"`
	NoGuardLootPreview    []netcode.ActorID   `json:"no_guard_loot_preview,omitempty"`
	RangedSkills          RangedSkills        `json:"ranged_skills"`
	Spatial               *spatial.View       `json:"spatial,omitempty"`
	MechanismLocations    []MechanismLocation `json:"mechanism_locations,omitempty"`
	PuzzleResets          []string            `json:"puzzle_resets,omitempty"`
	ForbidCharacterSwitch bool                `json:"forbid_character_switch,omitempty"`
}

type GuardDropPreview struct {
	Key      string `json:"key"`
	Quantity int64  `json:"quantity"`
}

// InterestGrid is the live exploration catalog's shared policy for network
// actors, regional state and personal loot.
// RootMap is the authored map that owns the world shared by its attachments.
func (m Layout) RootMap() string {
	if m.Parent != "" {
		return m.Parent
	}
	return m.Key
}

func (m Layout) InterestGrid() netcode.RecordGrid {
	grid := netcode.RecordGrid{CellSize: 8000, Radius: 1, IdleGraceTicks: 60}
	if m.RecordGrid != nil {
		grid = *m.RecordGrid
	}
	grid.SpatialActors = true
	if m.Spatial != nil && grid.CellSize > 0 && m.Spatial.Network.Horizontal > 0 {
		// A visible actor can straddle cell boundaries. The grid only gathers
		// candidates; the mode applies its exact range afterward.
		size := int64(grid.CellSize)
		grid.Radius = uint32((int64(m.Spatial.Network.Horizontal) + size - 1) / size)
	}
	return grid
}

func (m Layout) CollisionGraceTicks() uint32 {
	if m.CollisionIdleGrace != nil {
		return *m.CollisionIdleGrace
	}
	return m.InterestGrid().IdleGraceTicks
}

func (m *Layout) View() (MapView, error) {
	if m.Spatial != nil {
		if m.spatialRevision == "" {
			copy := *m
			if err := copy.PrepareSpatial(); err != nil {
				return MapView{}, err
			}
			m = &copy
		}
		view := m.Spatial.View()
		return MapView{Key: m.Key, Name: m.Name, Bounds: m.Bounds, Camp: m.Camp, CellSize: m.InterestGrid().CellSize,
			Revision: m.spatialRevision, Spatial: &view, RangedSkills: m.ProjectileSkills(),
			ForbidCharacterSwitch: m.ForbidCharacterSwitch, RevivalPoints: m.publicRevivalPoints(),
			Indoor: m.Parent != "", PuzzleDoors: m.HasSpatialDoors(), MechanismLocations: m.mechanismLocations(), PuzzleResets: m.puzzleResets()}, nil
	}
	catalog, err := m.CollisionCatalog()
	if err != nil {
		return MapView{}, err
	}
	view := MapView{Key: m.Key, Revision: catalog.groundRevision, Name: m.Name, Bounds: m.Bounds,
		Camp: m.Camp, Indoor: m.Parent != "", Home: m.Home, CellSize: m.InterestGrid().CellSize, PuzzleDoors: catalog.HasPuzzleDoors(),
		RangedSkills: m.ProjectileSkills(), ForbidCharacterSwitch: m.ForbidCharacterSwitch, RevivalPoints: m.publicRevivalPoints(), PuzzleResets: m.puzzleResets()}
	if m.Furnishing != nil {
		view.FurnitureItems = slices.Clone(m.Furnishing.Items)
	}
	view.AffinityDevices = slices.Clone(m.AffinityDevices)
	if m.Drop != nil {
		view.PreviewGuardDrop = &GuardDropPreview{Key: m.Drop.Item, Quantity: m.Drop.Quantity}
		for i := range m.Guards {
			actor := combat.FirstGuardActor + netcode.ActorID(i)
			if !m.CanPreviewGuardDrop(actor) {
				view.NoGuardLootPreview = append(view.NoGuardLootPreview, actor)
			}
		}
	}
	return view, nil
}

func (m Layout) Portal(key string) (Portal, bool) {
	if m.portalIndex != nil {
		i, found := m.portalIndex[key]
		if found {
			return m.Portals[i], true
		}
		return Portal{}, false
	}
	for _, portal := range m.Portals {
		if portal.Key == key {
			return portal, true
		}
	}
	return Portal{}, false
}

// CanEnter applies the expedition's life, visibility and distance rules.
func (m Layout) CanEnter(portal Portal, actor netcode.ActorState) bool {
	return combat.ReadView(actor).GetHealth() > 0 && m.withinInteractionRange(actor, portal.SpatialPoint(), portal.Radius) &&
		(m.Spatial != nil || m.RecordGrid != nil && m.RecordGrid.InView(actor, 0, portal.Position.X, portal.Position.Z))
}

// ActorCanInteract applies the map's availability rule to an admitted actor.
func (m Layout) ActorCanInteract(actor netcode.ActorState) bool {
	return m.Home || combat.ReadView(actor).GetHealth() > 0
}

func (m Layout) CanInteractAt(actor netcode.ActorState, point spatial.Point, radius int32) bool {
	return m.ActorCanInteract(actor) && m.withinInteractionRange(actor, point, radius)
}

func (m Layout) withinInteractionRange(actor netcode.ActorState, point spatial.Point, radius int32) bool {
	if m.Spatial != nil {
		return m.Spatial.CanInteract(spatial.Point{X: actor.X, Y: actor.Y, Z: actor.Z}, point, actor.Space, radius)
	}
	return actor.Space == 0 && WithinRadius(Point{X: point.X, Z: point.Z}, actor, radius)
}

func WithinRadius(point Point, actor netcode.ActorState, radius int32) bool {
	x, z, limit := int64(point.X)-int64(actor.X), int64(point.Z)-int64(actor.Z), int64(radius)
	return x >= -limit && x <= limit && z >= -limit && z <= limit && x*x+z*z <= limit*limit
}

// PortalRecords seeds regional replication once per room. The layout is immutable
// during the room's lifetime, so its ordinals also identify records during replay.
func (m Layout) PortalRecords() ([]netcode.RegionChange, error) {
	if m.collision != nil {
		return m.collision.allPortalChanges(), nil
	}
	changes := make([]netcode.RegionChange, 0, len(m.Portals))
	for i, p := range m.Portals {
		change, err := portalRecord(i, p)
		if err != nil {
			return nil, err
		}
		if m.Spatial != nil {
			change.Space = m.Spatial.Simulation.SpaceAt(p.SpatialPoint())
		}
		changes = append(changes, change)
	}
	return changes, nil
}

func portalRecord(ordinal int, p Portal) (netcode.RegionChange, error) {
	public := struct {
		Key      string `json:"key"`
		Name     string `json:"name"`
		Position Point  `json:"position"`
		Height   int32  `json:"height,omitempty"`
		Radius   int32  `json:"radius"`
	}{p.Key, p.Name, p.Position, p.Height, p.Radius}
	data, err := json.Marshal(public)
	if err != nil {
		return netcode.RegionChange{}, err
	}
	record := netcode.RoomRecord{Collection: "portals", ID: strconv.Itoa(ordinal), Data: data}
	return netcode.RegionChange{Record: record, X: p.Position.X, Z: p.Position.Z}, nil
}

func (m Layout) RoomInitial() ([]byte, error) {
	if m.Spatial == nil {
		catalog, err := m.CollisionCatalog()
		if err != nil {
			return nil, err
		}
		if err := catalog.CheckProjectileCapacity(m, m.Capacity); err != nil {
			return nil, fmt.Errorf("exploration map %q: %w", m.Key, err)
		}
		m.RangedSkills = m.ProjectileSkills()
	} else if m.spatialRevision == "" {
		if err := m.PrepareSpatial(); err != nil {
			return nil, err
		}
	}
	if m.Spatial != nil {
		if err := m.CheckSpatialProjectileCapacity(m.Capacity); err != nil {
			return nil, err
		}
	}
	grid := m.InterestGrid()
	m.RecordGrid = &grid
	data, err := json.Marshal(m)
	if err == nil && len(data) > netcode.MaxInitialBytes {
		return nil, fmt.Errorf("exploration map %q exceeds the %d-byte initial data budget", m.Key, netcode.MaxInitialBytes)
	}
	return data, err
}

func (m Layout) Walkable(point Point) bool {
	if m.collision != nil {
		return m.collision.Walkable(0, point)
	}
	if !m.Bounds.Contains(point) {
		return false
	}
	for _, blocker := range m.Blockers {
		if blocker.Contains(point) {
			return false
		}
	}
	return true
}

func (m Layout) Validate() error {
	if m.Spatial != nil {
		return m.PrepareSpatial()
	}
	_, err := m.compileCollision()
	return err
}

// CollisionCatalog returns the map's shared immutable data. A layout loaded
// through Load is validated and compiled once. Replay can compile its embedded
// authored layout without a live map catalog.
func (m Layout) CollisionCatalog() (*CollisionCatalog, error) {
	if m.collision != nil {
		return m.collision, nil
	}
	return m.compileCollision()
}

func (m Layout) compileCollision() (*CollisionCatalog, error) {
	if !validKey(m.Key) || !validLabel(m.Name) || m.Capacity < 1 || m.Capacity > netcode.MaxRoomPlayers ||
		!m.Bounds.valid() || len(m.Guards) > maxMapGuards ||
		len(m.CollisionLayers) >= maxMapLayers || len(m.CollisionTransitions) > maxMapTransitions ||
		len(m.SpatialSafeReturns) != 0 ||
		m.DetectionRange < 1 || m.DetectionRange > 32_000 {
		return nil, fmt.Errorf("invalid exploration layout %q", m.Key)
	}
	grid := m.InterestGrid()
	if err := grid.Validate(); err != nil {
		return nil, fmt.Errorf("exploration layout %q: %w", m.Key, err)
	}
	collision, err := newCollisionCatalog(m, grid)
	if err != nil {
		return nil, fmt.Errorf("exploration map %q: %w", m.Key, err)
	}
	if !collision.Walkable(0, m.Camp) {
		return nil, fmt.Errorf("camp is blocked in %q", m.Key)
	}
	if m.PlayerStart != nil && (m.Parent != "" || !collision.Walkable(0, *m.PlayerStart)) {
		return nil, fmt.Errorf("invalid player start in %q", m.Key)
	}
	if err := m.validateRecovery(collision); err != nil {
		return nil, err
	}
	if err := m.validateFurnishing(); err != nil {
		return nil, err
	}
	if err := m.validateAffinityDevices(); err != nil {
		return nil, err
	}
	keys := make(map[string]bool, len(m.Portals))
	for _, p := range m.Portals {
		if !validKey(p.Key) || keys[p.Key] || !validLabel(p.Name) || !validKey(p.Destination) ||
			p.Radius < 1 || p.Radius > 3_000 || p.Height != 0 || p.ArrivalHeight != 0 || !collision.Walkable(0, p.Position) {
			return nil, fmt.Errorf("invalid portal %q in %q", p.Key, m.Key)
		}
		keys[p.Key] = true
	}
	if !validDropAudience(m.DropAudience) || m.DropAudience != "" && m.Drop == nil || !validGuardDrop(m.Drop) {
		return nil, fmt.Errorf("invalid drop in %q", m.Key)
	}
	if m.EncounterScaling != nil {
		if err := m.EncounterScaling.Validate(); err != nil {
			return nil, fmt.Errorf("exploration map %q: %w", m.Key, err)
		}
	}
	if err := m.validateCriticalEncounters(); err != nil {
		return nil, err
	}
	if err := m.validateWorldLoot(); err != nil {
		return nil, err
	}
	if m.OrdinaryGuardRespawnSeconds > MaxGuardRefreshSeconds {
		return nil, fmt.Errorf("exploration map %q ordinary_guard_respawn_seconds exceeds one day", m.Key)
	}
	if err := m.validateGuardSpawnKeys(); err != nil {
		return nil, err
	}
	if err := m.validateGuardAffinity(); err != nil {
		return nil, err
	}
	if err := m.validateGuardSpawnRules(); err != nil {
		return nil, err
	}
	if err := collision.indexPortals(m.Portals); err != nil {
		return nil, err
	}
	if err := collision.indexWorldObjects(m.WorldObjects); err != nil {
		return nil, fmt.Errorf("exploration map %q: %w", m.Key, err)
	}
	if err := collision.CheckProjectileCapacity(m, m.Capacity); err != nil {
		return nil, fmt.Errorf("exploration map %q: %w", m.Key, err)
	}
	if err := collision.indexCollectionNodes(m.CollectionNodes); err != nil {
		return nil, fmt.Errorf("exploration map %q: %w", m.Key, err)
	}
	return collision, nil
}

func Load(path string) ([]Layout, error) {
	data := defaultLayouts
	if path != "" {
		var err error
		data, err = os.ReadFile(path)
		if err != nil {
			return nil, err
		}
	}
	var catalog struct {
		Version int      `json:"format_version"`
		Maps    []Layout `json:"maps"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&catalog); err != nil {
		return nil, err
	}
	if catalog.Version != 1 || len(catalog.Maps) == 0 || decoder.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("invalid exploration catalog version or contents")
	}
	byKey := make(map[string]Layout, len(catalog.Maps))
	skillKeys := make(map[uint32]string)
	for i := range catalog.Maps {
		m := &catalog.Maps[i]
		if m.Dungeon != nil {
			return nil, fmt.Errorf("map %q: dungeon rules belong in the activity definition", m.Key)
		}
		if m.SpatialCampaign {
			return nil, fmt.Errorf("map %q: saved world policy belongs in gameplay.worlds", m.Key)
		}
		if m.ProjectileFlightLimit != 0 {
			return nil, fmt.Errorf("map %q: projectile flight capacity is derived from combat skills and characters", m.Key)
		}
		grid := m.InterestGrid()
		m.RecordGrid = &grid
		if m.Spatial != nil {
			if err := m.PrepareSpatial(); err != nil {
				return nil, err
			}
		} else {
			collision, err := m.compileCollision()
			if err != nil {
				return nil, err
			}
			m.collision = collision
		}
		skills := m.ProjectileSkills()
		for _, action := range slices.Sorted(maps.Keys(skills)) {
			key := skills[action].Key
			if registered, found := skillKeys[action]; found && registered != key {
				return nil, fmt.Errorf("exploration map %q uses ranged action %d for %q, already defined as %q", m.Key, action, key, registered)
			}
			skillKeys[action] = key
		}
		if _, found := byKey[m.Key]; found || m.Key == "arena" {
			return nil, fmt.Errorf("duplicate or reserved map key %q", m.Key)
		}
		m.portalIndex = make(map[string]int, len(m.Portals))
		for j, p := range m.Portals {
			m.portalIndex[p.Key] = j
		}
		byKey[m.Key] = *m
	}
	for _, m := range catalog.Maps {
		if m.Home && m.HasWorldLoot() {
			return nil, fmt.Errorf("map %q must belong to a permanent adventure world to configure ground loot or Boss rewards", m.Key)
		}
		if m.Home && (m.Parent != "" || m.Spatial != nil || len(m.Guards) != 0 || len(m.RevivalPoints) != 0 ||
			len(m.RecoveryHazards) != 0 || len(m.RangedSkills) != 0) {
			return nil, fmt.Errorf("home map %q requires an independent map without combat or revival content", m.Key)
		}
		for _, p := range m.Portals {
			dest, found := byKey[p.Destination]
			if !found || (m.Spatial != nil) != (dest.Spatial != nil) || !dest.validPortalArrival(p) ||
				!(m.Parent == "" && dest.Parent == m.Key || m.Parent == dest.Key && dest.Parent == "") {
				return nil, fmt.Errorf("invalid destination for portal %q in %q", p.Key, m.Key)
			}
		}
		if m.Parent != "" {
			parent, found := byKey[m.Parent]
			if !found || parent.Home || parent.Parent != "" || len(m.Portals) == 0 ||
				!slices.ContainsFunc(parent.Portals, func(portal Portal) bool { return portal.Destination == m.Key }) {
				return nil, fmt.Errorf("invalid parent or missing return portal in %q", m.Key)
			}
		}
	}
	return catalog.Maps, nil
}

func validKey(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func validLabel(s string) bool {
	return strings.TrimSpace(s) != "" && len([]rune(s)) <= 32 && !strings.ContainsAny(s, "\x00\r\n\t")
}
