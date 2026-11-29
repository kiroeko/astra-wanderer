package exploration

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/game/projectile"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const OpenDoorCollection = "puzzle.open-doors"

func sortedPuzzleDoors(objects []WorldObject) []WorldObject {
	var doors []WorldObject
	for _, object := range objects {
		if object.OpensDoor != nil {
			doors = append(doors, object)
		}
	}
	slices.SortFunc(doors, func(a, b WorldObject) int { return cmp.Compare(a.Key, b.Key) })
	return doors
}

func (b CollisionBlocker) IsOpen(opened map[string]bool) bool {
	return b.Mechanism != "" && opened[b.Mechanism]
}

func (c *CollisionCatalog) HasPuzzleDoors() bool { return len(c.openDoors) != 0 }

func (c *CollisionCatalog) DefinesPuzzleDoor(key string) bool { return len(c.openDoors[key]) != 0 }

func (c *CollisionCatalog) indexOpenDoor(block CollisionBlocker) error {
	if c.openDoors == nil {
		c.openDoors = make(map[string][]netcode.RegionChange)
	}
	if !validKey(block.Mechanism) || c.DefinesPuzzleDoor(block.Mechanism) {
		return fmt.Errorf("invalid or duplicate door mechanism %q", block.Mechanism)
	}
	// A reliable regional record is anchored inside every cell touched by the
	// door. A player can learn a remote door's state without seeing its lever.
	first, last := collisionCellBounds(c.grid, block.Bounds)
	if collisionCellCount(first, last) > WorldObjectRecordsPerTick {
		return fmt.Errorf("door for %q spans too many cells", block.Mechanism)
	}
	var records []netcode.RegionChange
	for cell := range collisionCells(first, last) {
		records = append(records, netcode.RegionChange{
			X: max(block.Bounds.Min.X, int32(cell.X*int64(c.grid.CellSize))),
			Z: max(block.Bounds.Min.Z, int32(cell.Z*int64(c.grid.CellSize))),
			Record: netcode.RoomRecord{Collection: OpenDoorCollection,
				ID: strconv.FormatUint(uint64(block.ID), 36) + "." + strconv.Itoa(len(records)), Data: []byte(block.Mechanism)},
		})
	}
	c.openDoors[block.Mechanism] = records
	return nil
}

func (c *CollisionCatalog) AppendDoorChanges(dst []netcode.RegionChange, key string, open bool) []netcode.RegionChange {
	for _, record := range c.openDoors[key] {
		if open {
			record.Record.Data = slices.Clone(record.Record.Data)
		} else {
			record.Remove = true
			record.Record.Data = nil
		}
		dst = append(dst, record)
	}
	return dst
}

// InteractionSegmentClear tests the path across both static geometry and all
// still-closed doors. Callers separately test proximity, actor state and rights.
func (c *CollisionCatalog) InteractionSegmentClear(from, to Point, opened map[string]bool) bool {
	ground, _ := c.layer(0)
	if !ground.Bounds.Contains(from) || !ground.Bounds.Contains(to) {
		return false
	}
	path := projectile.Segment{From: projectile.Point(from), To: projectile.Point(to)}
	clearPath := true
	projectile.VisitCells(c.grid, 0, path, func(cell netcode.ChunkID) bool {
		c.ForEachBlocker(CollisionTile{Cell: cell}, func(blocker CollisionBlocker) bool {
			box := projectile.Rect{Min: projectile.Point(blocker.Bounds.Min), Max: projectile.Point(blocker.Bounds.Max)}
			clearPath = blocker.IsOpen(opened) || !box.Intersects(path)
			return clearPath
		})
		return clearPath
	})
	return clearPath
}

func OpenMechanisms(state []byte, mapKey string) (map[string]bool, error) {
	keys, err := ActiveWorldObjects(state, mapKey)
	if err != nil {
		return nil, err
	}
	active := make(map[string]bool, len(keys))
	for _, key := range keys {
		active[key] = true
	}
	return active, nil
}
