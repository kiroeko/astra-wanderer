package netcode

import (
	"errors"
	"fmt"
	"maps"
	"slices"
)

const (
	MaxRegionalRecords      = 65_536
	MaxRegionalRecordBytes  = 32 << 20
	MaxRegionChangesPerTick = 4_096
)

// RecordGrid uses the same units and spaces as ActorState. Radius is the number
// of neighboring horizontal cells in each direction in the actor's Space.
type RecordGrid struct {
	CellSize int32  `json:"cell_size"`
	Radius   uint32 `json:"radius"`
	// SpatialActors projects actor snapshots and actor-addressed events through this grid.
	SpatialActors bool `json:"spatial_actors,omitempty"`
	// IdleGraceTicks keeps a previously demanded chunk awake after its last observer leaves.
	IdleGraceTicks uint32 `json:"idle_grace_ticks,omitempty"`
	// Zero selects the default resident budget. These limits are independent
	// of the number of visible records or bytes allowed on a single client.
	MaxRecords int32 `json:"max_records,omitempty"`
	MaxBytes   int64 `json:"max_bytes,omitempty"`
}

func (g RecordGrid) Validate() error {
	if g.CellSize <= 0 || g.Radius > 8 {
		return errors.New("record grid requires positive cell_size and radius in [0,8]")
	}
	if g.MaxRecords < 0 || g.MaxBytes < 0 {
		return errors.New("record grid max_records and max_bytes must be nonnegative")
	}
	return nil
}

// RecordLimit is the maximum number of resident regional records at this grid's
// configured budget. A nil grid also uses the default for map validation.
func (g *RecordGrid) RecordLimit() int {
	if g == nil || g.MaxRecords == 0 {
		return MaxRegionalRecords
	}
	return int(g.MaxRecords)
}

// ByteLimit is the maximum charged size of resident regional records.
func (g *RecordGrid) ByteLimit() int64 {
	if g == nil || g.MaxBytes == 0 {
		return MaxRegionalRecordBytes
	}
	return g.MaxBytes
}

// RegionalWorld opts into room-managed spatial indexing. Its grid is fixed at
// creation. InitialFrame seeds all regional records; Step emits only mutations.
type RegionalWorld interface {
	World
	RecordGrid() RecordGrid
}

// RegionChange upserts one record at a world position. A move or ownership
// change carries the whole new value. To delete, supply only the key and Remove.
type RegionChange struct {
	Record RoomRecord
	Space  uint32
	X, Z   int32
	Remove bool `json:",omitempty"`
}

type regionRecordKey struct{ collection, id string }

func regionKey(record RoomRecord) regionRecordKey {
	return regionRecordKey{record.Collection, record.ID}
}

type regionCell struct {
	space uint32
	x, z  int64
}

func cellCoordinate(position, size int32) int64 {
	p, s := int64(position), int64(size)
	result := p / s
	if p%s < 0 {
		result--
	}
	return result
}

func (g RecordGrid) cell(space uint32, x, z int32) regionCell {
	return regionCell{space, cellCoordinate(x, g.CellSize), cellCoordinate(z, g.CellSize)}
}

func (g RecordGrid) contains(center, cell regionCell) bool {
	radius := int64(g.Radius)
	return center.space == cell.space && cell.x >= center.x-radius && cell.x <= center.x+radius &&
		cell.z >= center.z-radius && cell.z <= center.z+radius
}

// InView checks whether the observer subscribes to a world position.
// Gameplay interactions use the same cell boundaries as regional replication.
func (g RecordGrid) InView(observer ActorState, space uint32, x, z int32) bool {
	return g.CellSize > 0 && g.contains(g.cell(observer.Space, observer.X, observer.Z), g.cell(space, x, z))
}

type regionEntry struct {
	cell   regionCell
	record RoomRecord
	x, z   int32
}

type regionBucket struct {
	records            []RoomRecord
	bytes              int64
	owners             int
	revision, previous uint64
	// Only the fields affected by the latest edit. Older snapshots still
	// work via normal key diff when a seat misses more than one cell edit.
	before, after []RoomRecord
}

// Bucket slices and normalized payloads are immutable. Only a changed bucket
// gets a replacement slice, so checkpoints and seat baselines may share them.
type regionIndex struct {
	grid     RecordGrid
	entries  map[regionRecordKey]regionEntry
	cells    map[regionCell]*regionBucket
	bytes    int64
	revision uint64
}

func newRegionIndex(grid *RecordGrid) *regionIndex {
	if grid == nil {
		return nil
	}
	return &regionIndex{grid: *grid, entries: make(map[regionRecordKey]regionEntry), cells: make(map[regionCell]*regionBucket)}
}

func (idx *regionIndex) fork() *regionIndex {
	if idx == nil {
		return nil
	}
	return &regionIndex{grid: idx.grid, entries: maps.Clone(idx.entries), cells: maps.Clone(idx.cells), bytes: idx.bytes, revision: idx.revision}
}

func normalizeRegionChanges(input []RegionChange, tick Tick, grid *RecordGrid) ([]RegionChange, error) {
	if len(input) == 0 {
		return nil, nil
	}
	limit := MaxRegionChangesPerTick
	if tick == 0 {
		limit = grid.RecordLimit()
	}
	if len(input) > limit {
		return nil, fmt.Errorf("regional change count exceeds %d", limit)
	}
	changes := slices.Clone(input)
	slices.SortFunc(changes, func(a, b RegionChange) int { return compareRecordKey(a.Record, b.Record) })
	var size int64
	for i := range changes {
		change := &changes[i]
		record := &change.Record
		if !validRecordName(record.Collection, 32) || !validRecordName(record.ID, 48) || len(record.Data) > MaxRecordData {
			return nil, errors.New("invalid regional record key or payload")
		}
		if i > 0 && compareRecordKey(changes[i-1].Record, *record) == 0 {
			return nil, fmt.Errorf("duplicate regional change %s/%s", record.Collection, record.ID)
		}
		if change.Remove && (tick == 0 || record.Owner != 0 || len(record.Data) != 0 || record.Incarnation != 0 || change.Space != 0 || change.X != 0 || change.Z != 0) {
			return nil, errors.New("regional deletion requires an existing key only")
		}
		if tick == 0 {
			size += int64(record.budgetSize())
			if size > grid.ByteLimit() {
				return nil, fmt.Errorf("regional seed exceeds %d bytes", grid.ByteLimit())
			}
		}
		record.Data = slices.Clone(record.Data)
		record.projectionGeneration = 0
	}
	return changes, nil
}

// Validate the complete transition before external effects or journal writes.
// The room goroutine is the only writer of this live index.
func (idx *regionIndex) validate(frame Frame) error {
	if idx == nil {
		if len(frame.RegionChanges) > 0 {
			return errors.New("regional records require a RegionalWorld")
		}
		if hasPositionedEvents(frame.Events) {
			return errors.New("local events require a RegionalWorld")
		}
		return nil
	}
	count, size := len(idx.entries), idx.bytes
	for _, change := range frame.RegionChanges {
		old, exists := idx.entries[regionKey(change.Record)]
		if exists {
			size -= int64(old.record.budgetSize())
			count--
		}
		if change.Remove {
			if !exists {
				return fmt.Errorf("unknown regional deletion %s/%s", change.Record.Collection, change.Record.ID)
			}
		} else {
			size += int64(change.Record.budgetSize())
			count++
		}
	}
	for _, record := range frame.Records {
		_, exists := idx.entries[regionKey(record)]
		i, changed := slices.BinarySearchFunc(frame.RegionChanges, record, func(c RegionChange, r RoomRecord) int {
			return compareRecordKey(c.Record, r)
		})
		if changed {
			exists = !frame.RegionChanges[i].Remove
		}
		if exists {
			return fmt.Errorf("duplicate regional/global record %s/%s", record.Collection, record.ID)
		}
	}
	if count > idx.grid.RecordLimit() || size > idx.grid.ByteLimit() {
		return fmt.Errorf("regional records require %d records and %d bytes; configured limits %d and %d", count, size, idx.grid.RecordLimit(), idx.grid.ByteLimit())
	}
	return nil
}

type regionEdit struct {
	record RoomRecord
	remove bool
	old    RoomRecord
}

func (idx *regionIndex) apply(changes []RegionChange, retainBefore bool) map[regionRecordKey]regionEntry {
	if len(changes) == 0 {
		return nil
	}
	idx.revision++
	var before map[regionRecordKey]regionEntry
	if retainBefore {
		before = make(map[regionRecordKey]regionEntry, len(changes))
	}
	edits := make(map[regionCell][]regionEdit)
	for _, change := range changes {
		record := change.Record
		key := regionKey(record)
		old, exists := idx.entries[key]
		cell := idx.grid.cell(change.Space, change.X, change.Z)
		if !change.Remove && exists && old.cell == cell && sameHistoricalRecord(old.record, record) {
			// Movement inside one cell changes rewind coordinates but leaves
			// the contents used by every nearby seat exactly the same.
			if old.x != change.X || old.z != change.Z {
				if retainBefore {
					before[key] = old
				}
				old.x, old.z = change.X, change.Z
				idx.entries[key] = old
			}
			continue
		}
		if retainBefore {
			before[key] = old
		}
		if exists {
			idx.bytes -= int64(old.record.budgetSize())
			if change.Remove || old.cell != cell {
				edits[old.cell] = append(edits[old.cell], regionEdit{record: old.record, remove: true, old: old.record})
			}
		}
		if change.Remove {
			delete(idx.entries, key)
		} else {
			idx.bytes += int64(record.budgetSize())
			idx.entries[key] = regionEntry{cell: cell, record: record, x: change.X, z: change.Z}
			edit := regionEdit{record: record}
			if exists && old.cell == cell {
				edit.old = old.record
			}
			edits[cell] = append(edits[cell], edit)
		}
	}
	for cell, changes := range edits {
		bucket := patchRegionBucket(idx.cells[cell], changes, idx.revision)
		if len(bucket.records) == 0 {
			delete(idx.cells, cell)
		} else {
			idx.cells[cell] = bucket
		}
	}
	return before
}

// Both inputs are ordered by key. Replace only this cell, without iterating
// any other cells or sorting all the records in the world.
func patchRegionBucket(previous *regionBucket, changes []regionEdit, revision uint64) *regionBucket {
	bucket := &regionBucket{revision: revision}
	var old []RoomRecord
	if previous != nil {
		old = previous.records
		bucket.bytes, bucket.owners, bucket.previous = previous.bytes, previous.owners, previous.revision
	}
	next := make([]RoomRecord, 0, len(old)+len(changes))
	for _, change := range changes {
		if change.old.ID != "" {
			bucket.bytes -= int64(change.old.budgetSize())
			if change.old.Owner != 0 {
				bucket.owners--
			}
			bucket.before = append(bucket.before, change.old)
		}
		for len(old) > 0 && compareRecordKey(old[0], change.record) < 0 {
			next = append(next, old[0])
			old = old[1:]
		}
		if len(old) > 0 && compareRecordKey(old[0], change.record) == 0 {
			old = old[1:]
		}
		if !change.remove {
			next = append(next, change.record)
			bucket.bytes += int64(change.record.budgetSize())
			if change.record.Owner != 0 {
				bucket.owners++
			}
			if previous != nil {
				bucket.after = append(bucket.after, change.record)
			}
		}
	}
	bucket.records = append(next, old...)
	return bucket
}

func (idx *regionIndex) visit(center regionCell, visit func(regionCell, *regionBucket) bool) bool {
	if idx == nil {
		return true
	}
	radius := int64(idx.grid.Radius)
	for x := center.x - radius; x <= center.x+radius; x++ {
		for z := center.z - radius; z <= center.z+radius; z++ {
			cell := regionCell{center.space, x, z}
			if bucket := idx.cells[cell]; bucket != nil && !visit(cell, bucket) {
				return false
			}
		}
	}
	return true
}
