package exploration

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	maxMapGuards                = 32_768
	maxMapBlockers              = 65_536
	maxCollisionCellReferences  = 1 << 20
	maxMapLayers                = 256
	maxMapTransitions           = 4_096
	maxVerticalPrefetchDistance = 32_000
	maxTransitionLandingCells   = 81
	maxPrefetchTiles            = 1_024
)

// CollisionTile identifies a walkable surface in a horizontal AOI cell.
// Several layers may occupy the same netcode.ChunkID without changing its Space.
type CollisionTile struct {
	Cell  netcode.ChunkID
	Layer uint32
}

type CollisionBlocker struct {
	ID        uint32 `json:"id"`
	Bounds    Rect   `json:"bounds"`
	Mechanism string `json:"mechanism,omitempty"`
}

// GuardSpawn IDs are stable within an authored map release and independent of
// the current resident guards. The ABI may use a separate runtime actor ID.
type GuardSpawn struct {
	ID       uint32
	Position Point
}

type CollisionLayerInfo struct {
	ID     uint32 `json:"id"`
	Height int32  `json:"height"`
	Bounds Rect   `json:"bounds"`
}

type CollisionLayer struct {
	CollisionLayerInfo
	Blockers []Rect `json:"blockers"`
}

// CollisionTransition defines a directional connection between surfaces.
// Activation is the takeoff, entrance, shaft or lift area on From. Landing
// identifies the destination collision tiles, even for an offset elevator.
type CollisionTransition struct {
	From             uint32      `json:"from"`
	To               uint32      `json:"to"`
	Kind             string      `json:"kind"`
	Activation       Rect        `json:"activation"`
	Landing          Rect        `json:"landing"`
	PrefetchDistance int32       `json:"prefetch_distance"`
	HeightBand       *HeightBand `json:"height_band,omitempty"`
	Residency        string      `json:"residency,omitempty"`
}

// HeightBand is an inclusive vertical interval in map units.
type HeightBand struct {
	Min int32 `json:"min"`
	Max int32 `json:"max"`
}

type CollisionResidency uint8

const (
	ResultOnly CollisionResidency = iota + 1
	CollisionOnly
	ActiveSimulation
)

type CollisionPrefetch struct {
	Layer     uint32
	Envelope  Rect
	Height    HeightBand
	Residency CollisionResidency
}

type CollisionTileRequest struct {
	Tile      CollisionTile
	Residency CollisionResidency
}

type collisionLayerIndex struct {
	first, last netcode.ChunkID
	blockers    map[netcode.ChunkID][]uint32
	transitions map[netcode.ChunkID][]int
}

type collisionTransitionIndex struct {
	source        Rect
	landing       []CollisionTile
	height        HeightBand
	heightLimited bool
	residency     CollisionResidency
}

// CollisionCatalog contains immutable data for one map release. Room worlds
// share it and materialize only the tiles and spawns they currently need.
type CollisionCatalog struct {
	groundRevision  string
	grid            netcode.RecordGrid
	layerInfo       []CollisionLayerInfo
	layers          map[uint32]*collisionLayerIndex
	blockers        []CollisionBlocker
	openDoors       map[string][]netcode.RegionChange
	guards          map[netcode.ChunkID][]GuardSpawn
	portals         []netcode.RegionChange
	portalCells     map[netcode.ChunkID][]int
	worldObjects    map[string]WorldObject
	worldObjectIDs  map[string]string
	regionFootprint netcode.RegionUpdateCost
	objectCells     map[netcode.ChunkID][]WorldObject
	collectionNodes map[string]CollectionNode
	collectionCells map[netcode.ChunkID][]CollectionNode
	transitions     []collisionTransitionIndex
}

func (c *CollisionCatalog) Grid() netcode.RecordGrid { return c.grid }

func (c *CollisionCatalog) Layers() []CollisionLayerInfo { return slices.Clone(c.layerInfo) }

func (c *CollisionCatalog) HasTile(tile CollisionTile) bool {
	layer := c.layers[tile.Layer]
	cell := tile.Cell
	return layer != nil && cell.Space == 0 && layer.first.X <= cell.X && cell.X <= layer.last.X &&
		layer.first.Z <= cell.Z && cell.Z <= layer.last.Z
}

func (c *CollisionCatalog) ChunkExists(cell netcode.ChunkID) bool {
	return c.HasTile(CollisionTile{Cell: cell})
}

// Blockers returns a caller-owned copy of the tile's collision entries. The
// same blocker ID can occur in several tiles and represents the same shape.
func (c *CollisionCatalog) Blockers(tile CollisionTile) []CollisionBlocker {
	var blockers []CollisionBlocker
	c.ForEachBlocker(tile, func(blocker CollisionBlocker) bool {
		blockers = append(blockers, blocker)
		return true
	})
	return blockers
}

func (c *CollisionCatalog) ForEachBlocker(tile CollisionTile, visit func(CollisionBlocker) bool) {
	if layer := c.layers[tile.Layer]; layer != nil {
		for _, index := range layer.blockers[tile.Cell] {
			if !visit(c.blockers[index]) {
				break
			}
		}
	}
}

// RectsForCells returns the unique collision rectangles of selected cells in
// authored order, independent of their acquisition or traversal order.
func (c *CollisionCatalog) RectsForCells(cells []netcode.ChunkID, layer uint32) []Rect {
	return c.ClosedRectsForCells(cells, layer, nil)
}

// ClosedRectsForCells filters unlocked doors while preserving blocker order.
func (c *CollisionCatalog) ClosedRectsForCells(cells []netcode.ChunkID, layer uint32, opened map[string]bool) []Rect {
	entries := make(map[uint32]Rect)
	for _, cell := range cells {
		c.ForEachBlocker(CollisionTile{Cell: cell, Layer: layer}, func(blocker CollisionBlocker) bool {
			if !blocker.IsOpen(opened) {
				entries[blocker.ID] = blocker.Bounds
			}
			return true
		})
	}
	ids := make([]uint32, 0, len(entries))
	for id := range entries {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	rects := make([]Rect, 0, len(ids))
	for _, id := range ids {
		rects = append(rects, entries[id])
	}
	return rects
}

func (c *CollisionCatalog) Guards(cell netcode.ChunkID) []GuardSpawn {
	return slices.Clone(c.guards[cell])
}

func (c *CollisionCatalog) ForEachGuard(cell netcode.ChunkID, visit func(GuardSpawn)) {
	for _, guard := range c.guards[cell] {
		visit(guard)
	}
}

func (c *CollisionCatalog) indexPortals(portals []Portal) error {
	if len(portals) == 0 {
		return nil
	}
	c.portalCells = make(map[netcode.ChunkID][]int)
	c.portals = make([]netcode.RegionChange, 0, len(portals))
	for index, portal := range portals {
		record, err := portalRecord(index, portal)
		if err != nil {
			return err
		}
		c.portals = append(c.portals, record)
		cell := c.grid.ChunkAt(record.Space, record.X, record.Z)
		c.portalCells[cell] = append(c.portalCells[cell], index)
	}
	return nil
}

// PortalChanges returns only the records of one cell. Their stable authored
// ordinals are the same on load, unload, replay and the whole-map baseline.
func (c *CollisionCatalog) PortalChanges(cell netcode.ChunkID, awake bool) []netcode.RegionChange {
	return c.AppendPortalChanges(nil, cell, 0, c.PortalCount(cell), awake)
}

func (c *CollisionCatalog) PortalCount(cell netcode.ChunkID) int {
	return len(c.portalCells[cell])
}

func (c *CollisionCatalog) AppendPortalChanges(dst []netcode.RegionChange, cell netcode.ChunkID,
	first, end int, awake bool) []netcode.RegionChange {
	for _, ordinal := range c.portalCells[cell][first:end] {
		record := c.portals[ordinal]
		if awake {
			record.Record.Data = bytes.Clone(record.Record.Data)
		} else {
			record = netcode.RegionChange{Record: netcode.RoomRecord{Collection: record.Record.Collection, ID: record.Record.ID},
				Remove: true}
		}
		dst = append(dst, record)
	}
	return dst
}

func (c *CollisionCatalog) allPortalChanges() []netcode.RegionChange {
	changes := make([]netcode.RegionChange, len(c.portals))
	for index, record := range c.portals {
		record.Record.Data = bytes.Clone(record.Record.Data)
		changes[index] = record
	}
	return changes
}

func (c *CollisionCatalog) Walkable(layer uint32, point Point) bool {
	return c.WalkableWithDoors(layer, point, nil)
}

func (c *CollisionCatalog) WalkableWithDoors(layer uint32, point Point, opened map[string]bool) bool {
	index := c.layers[layer]
	info, found := c.layer(layer)
	if !found || !info.Bounds.Contains(point) {
		return false
	}
	for _, blocker := range index.blockers[c.grid.ChunkAt(0, point.X, point.Z)] {
		if entry := c.blockers[blocker]; !entry.IsOpen(opened) && entry.Bounds.Contains(point) {
			return false
		}
	}
	return true
}

// ForEachTile visits existing surface tiles in an inclusive horizontal
// envelope. This query never follows a transition.
func (c *CollisionCatalog) ForEachTile(box Rect, layer uint32, visit func(CollisionTile) bool) error {
	envelope, intersects, err := c.collisionEnvelope(layer, box)
	if err != nil || !intersects {
		return err
	}
	first, last := collisionCellBounds(c.grid, envelope)
	for cell := range collisionCells(first, last) {
		if !visit(CollisionTile{Cell: cell, Layer: layer}) {
			break
		}
	}
	return nil
}

// Prefetch returns the wanted residency now for the current surface envelope
// and only direct destination surfaces with a reachable trigger. Requery when
// the envelope changes. Two requests for the same tile keep the higher tier.
// The authority validates actual motion and arrival before switching layers.
func (c *CollisionCatalog) Prefetch(query CollisionPrefetch) ([]CollisionTileRequest, error) {
	if query.Height.Min > query.Height.Max || query.Residency > ActiveSimulation {
		return nil, fmt.Errorf("invalid collision height or residency")
	}
	envelope, intersects, err := c.collisionEnvelope(query.Layer, query.Envelope)
	if err != nil || !intersects {
		return nil, err
	}
	first, last := collisionCellBounds(c.grid, envelope)
	tileSet := make(map[CollisionTile]CollisionResidency)
	sourceResidency := query.Residency
	if sourceResidency == 0 {
		sourceResidency = CollisionOnly
	}
	triggers := make(map[int]struct{})
	index := c.layers[query.Layer]
	for cell := range collisionCells(first, last) {
		tileSet[CollisionTile{Cell: cell, Layer: query.Layer}] = sourceResidency
		for _, transition := range index.transitions[cell] {
			triggers[transition] = struct{}{}
		}
	}
	if sourceResidency >= CollisionOnly {
		for id := range triggers {
			entry := c.transitions[id]
			if entry.heightLimited && (query.Height.Min > entry.height.Max || entry.height.Min > query.Height.Max) {
				continue
			}
			if _, intersects := intersectRect(entry.source, envelope); !intersects {
				continue
			}
			for _, tile := range entry.landing {
				tileSet[tile] = max(tileSet[tile], entry.residency)
			}
			if len(tileSet) > maxPrefetchTiles {
				return nil, fmt.Errorf("reachable collision tiles exceed %d", maxPrefetchTiles)
			}
		}
	}
	requests := make([]CollisionTileRequest, 0, len(tileSet))
	for tile, residency := range tileSet {
		requests = append(requests, CollisionTileRequest{Tile: tile, Residency: residency})
	}
	slices.SortFunc(requests, func(a, b CollisionTileRequest) int {
		return compareCollisionTiles(a.Tile, b.Tile)
	})
	return requests, nil
}

func (c *CollisionCatalog) collisionEnvelope(layer uint32, box Rect) (Rect, bool, error) {
	info, found := c.layer(layer)
	if !found {
		return Rect{}, false, fmt.Errorf("unknown collision layer %d", layer)
	}
	if box.Min.X > box.Max.X || box.Min.Z > box.Max.Z {
		return Rect{}, false, fmt.Errorf("invalid collision envelope")
	}
	envelope, intersects := intersectRect(box, info.Bounds)
	if intersects {
		first, last := collisionCellBounds(c.grid, envelope)
		if collisionCellCount(first, last) > maxPrefetchTiles {
			return Rect{}, false, fmt.Errorf("collision envelope exceeds %d tiles", maxPrefetchTiles)
		}
	}
	return envelope, intersects, nil
}

func compareCollisionTiles(a, b CollisionTile) int {
	return cmp.Or(cmp.Compare(a.Cell.Space, b.Cell.Space), cmp.Compare(a.Layer, b.Layer),
		cmp.Compare(a.Cell.X, b.Cell.X), cmp.Compare(a.Cell.Z, b.Cell.Z))
}

func (c *CollisionCatalog) layer(id uint32) (CollisionLayerInfo, bool) {
	if i, found := slices.BinarySearchFunc(c.layerInfo, id, func(info CollisionLayerInfo, id uint32) int {
		return cmp.Compare(info.ID, id)
	}); found {
		return c.layerInfo[i], true
	}
	return CollisionLayerInfo{}, false
}

func newCollisionCatalog(layout Layout, grid netcode.RecordGrid) (*CollisionCatalog, error) {
	c := &CollisionCatalog{grid: grid, layers: make(map[uint32]*collisionLayerIndex, 1+len(layout.CollisionLayers)),
		guards: make(map[netcode.ChunkID][]GuardSpawn), transitions: make([]collisionTransitionIndex, 0, len(layout.CollisionTransitions))}
	const maxHeight = 1_000_000
	var authoredBlockers, references int64
	indexLayer := func(info CollisionLayerInfo, blockers []Rect, doors []WorldObject) error {
		if c.layers[info.ID] != nil || !info.Bounds.valid() || !layout.Bounds.containsRect(info.Bounds) ||
			info.Height < -maxHeight || info.Height > maxHeight {
			return fmt.Errorf("invalid collision layer %d", info.ID)
		}
		first, last := collisionCellBounds(grid, info.Bounds)
		index := &collisionLayerIndex{first: first, last: last,
			blockers: make(map[netcode.ChunkID][]uint32), transitions: make(map[netcode.ChunkID][]int)}
		c.layers[info.ID] = index
		c.layerInfo = append(c.layerInfo, info)
		indexBlocker := func(bounds Rect, mechanism string) error {
			authoredBlockers++
			if authoredBlockers > maxMapBlockers {
				return fmt.Errorf("map exceeds %d collision blockers", maxMapBlockers)
			}
			if !bounds.valid() || !info.Bounds.containsRect(bounds) {
				return fmt.Errorf("blocker outside collision layer %d", info.ID)
			}
			first, last := collisionCellBounds(grid, bounds)
			references += collisionCellCount(first, last)
			if references > maxCollisionCellReferences {
				return fmt.Errorf("map exceeds %d collision cell references", maxCollisionCellReferences)
			}
			blockerIndex := uint32(len(c.blockers))
			c.blockers = append(c.blockers, CollisionBlocker{ID: blockerIndex + 1, Bounds: bounds, Mechanism: mechanism})
			for cell := range collisionCells(first, last) {
				index.blockers[cell] = append(index.blockers[cell], blockerIndex)
			}
			return nil
		}
		for _, bounds := range blockers {
			if err := indexBlocker(bounds, ""); err != nil {
				return err
			}
		}
		for _, door := range doors {
			if err := indexBlocker(*door.OpensDoor, door.Key); err != nil {
				return fmt.Errorf("door for %q: %w", door.Key, err)
			}
			if err := c.indexOpenDoor(c.blockers[len(c.blockers)-1]); err != nil {
				return err
			}
		}
		return nil
	}
	if err := indexLayer(CollisionLayerInfo{Bounds: layout.Bounds}, layout.Blockers, sortedPuzzleDoors(layout.WorldObjects)); err != nil {
		return nil, err
	}
	// This version names immutable client geometry and its tile layout. Match
	// fingerprints separately cover the full rules and private map catalog.
	ground, err := json.Marshal(struct {
		Format   int
		Bounds   Rect
		CellSize int32
		Blockers []CollisionBlocker
	}{1, layout.Bounds, grid.CellSize, c.blockers})
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(ground)
	c.groundRevision = hex.EncodeToString(digest[:])
	// IDs follow authored order; sorting the public layer metadata doesn't
	// renumber the collision objects in the immutable catalog.
	for _, layer := range layout.CollisionLayers {
		if err := indexLayer(layer.CollisionLayerInfo, layer.Blockers, nil); err != nil {
			return nil, err
		}
	}
	slices.SortFunc(c.layerInfo, func(a, b CollisionLayerInfo) int { return cmp.Compare(a.ID, b.ID) })
	for index, spawn := range layout.Guards {
		if !c.Walkable(0, spawn) {
			return nil, fmt.Errorf("guard spawn %d is blocked", index+1)
		}
		cell := grid.ChunkAt(0, spawn.X, spawn.Z)
		c.guards[cell] = append(c.guards[cell], GuardSpawn{ID: uint32(index + 1), Position: spawn})
	}
	for i, transition := range layout.CollisionTransitions {
		from, fromFound := c.layer(transition.From)
		to, toFound := c.layer(transition.To)
		residency, ok := transition.residency()
		if !fromFound || !toFound || !ok || (from.ID == to.ID && transition.Kind != "teleport") ||
			!transition.activationOK(from.Bounds, to.Bounds) ||
			(transition.Kind == "fall" && to.Height >= from.Height) {
			return nil, fmt.Errorf("invalid collision transition %d", i+1)
		}
		source, _ := intersectRect(transition.Activation.expanded(transition.PrefetchDistance), from.Bounds)
		first, last := collisionCellBounds(grid, source)
		landingFirst, landingLast := collisionCellBounds(grid, transition.Landing)
		landingCount := collisionCellCount(landingFirst, landingLast)
		if landingCount > maxTransitionLandingCells {
			return nil, fmt.Errorf("collision transition %d landing exceeds %d tiles", i+1, maxTransitionLandingCells)
		}
		references += collisionCellCount(first, last) + landingCount
		if references > maxCollisionCellReferences {
			return nil, fmt.Errorf("map exceeds %d collision cell references", maxCollisionCellReferences)
		}
		entry := collisionTransitionIndex{source: source, landing: make([]CollisionTile, 0, landingCount), residency: residency}
		if transition.HeightBand != nil {
			entry.height = *transition.HeightBand
			entry.heightLimited = true
		}
		for cell := range collisionCells(landingFirst, landingLast) {
			entry.landing = append(entry.landing, CollisionTile{Cell: cell, Layer: to.ID})
		}
		for cell := range collisionCells(first, last) {
			index := c.layers[from.ID]
			index.transitions[cell] = append(index.transitions[cell], i)
		}
		c.transitions = append(c.transitions, entry)
	}
	return c, nil
}

func (t CollisionTransition) activationOK(from, to Rect) bool {
	const maxHeight = 1_000_000
	if t.HeightBand != nil && (t.HeightBand.Min < -maxHeight || t.HeightBand.Max > maxHeight ||
		t.HeightBand.Min > t.HeightBand.Max) {
		return false
	}
	switch t.Kind {
	case "stairs", "ramp", "jump", "fall", "elevator", "teleport":
		return t.Activation.valid() && t.Landing.valid() && from.containsRect(t.Activation) &&
			to.containsRect(t.Landing) && t.PrefetchDistance >= 0 && t.PrefetchDistance <= maxVerticalPrefetchDistance
	default:
		return false
	}
}

func (t CollisionTransition) residency() (CollisionResidency, bool) {
	switch t.Residency {
	case "", "collision":
		return CollisionOnly, true
	case "result":
		return ResultOnly, true
	case "simulation":
		return ActiveSimulation, true
	default:
		return 0, false
	}
}

func collisionCellBounds(grid netcode.RecordGrid, rect Rect) (first, last netcode.ChunkID) {
	return grid.ChunkAt(0, rect.Min.X, rect.Min.Z), grid.ChunkAt(0, rect.Max.X, rect.Max.Z)
}

func collisionCellCount(first, last netcode.ChunkID) int64 {
	return (last.X - first.X + 1) * (last.Z - first.Z + 1)
}

func collisionCells(first, last netcode.ChunkID) func(func(netcode.ChunkID) bool) {
	return func(yield func(netcode.ChunkID) bool) {
		for x := first.X; x <= last.X; x++ {
			for z := first.Z; z <= last.Z; z++ {
				if !yield(netcode.ChunkID{Space: first.Space, X: x, Z: z}) {
					return
				}
			}
		}
	}
}

func intersectRect(a, b Rect) (Rect, bool) {
	area := Rect{Min: Point{X: max(a.Min.X, b.Min.X), Z: max(a.Min.Z, b.Min.Z)},
		Max: Point{X: min(a.Max.X, b.Max.X), Z: min(a.Max.Z, b.Max.Z)}}
	return area, area.Min.X <= area.Max.X && area.Min.Z <= area.Max.Z
}

func (r Rect) containsRect(other Rect) bool { return r.Contains(other.Min) && r.Contains(other.Max) }

func (r Rect) expanded(distance int32) Rect {
	return Rect{Min: Point{X: r.Min.X - distance, Z: r.Min.Z - distance},
		Max: Point{X: r.Max.X + distance, Z: r.Max.Z + distance}}
}
