package netcode

import (
	"cmp"
	"slices"
	"strings"
)

// The room keeps a seat's view as ordered cells, with each cell's records
// ordered by key. Crossing a cell boundary shares all unchanged intersections.
type recordGroup struct {
	records []RoomRecord
	bytes   int64
	private bool
}

type selectedCell struct {
	key    regionCell
	bucket *regionBucket
	group  recordGroup
}

type recordSelection struct {
	center       regionCell
	globalSource []RoomRecord
	global       recordGroup
	cells        []selectedCell
	count        int
	bytes        int64
	private      bool
}

var emptySelection = &recordSelection{}

func (view *recordSelection) include(g recordGroup) bool {
	if len(g.records) > MaxVisibleRecords-view.count || g.bytes > MaxVisibleRecordBytes-view.bytes {
		return false
	}
	view.count += len(g.records)
	view.bytes += g.bytes
	view.private = view.private || g.private
	return true
}

func compareRegionCell(a, b regionCell) int {
	if v := cmp.Compare(a.space, b.space); v != 0 {
		return v
	}
	if v := cmp.Compare(a.x, b.x); v != 0 {
		return v
	}
	return cmp.Compare(a.z, b.z)
}

func (view *recordSelection) projectCell(key regionCell, bucket *regionBucket) (recordGroup, bool) {
	if view != nil {
		i, ok := slices.BinarySearchFunc(view.cells, key, func(c selectedCell, k regionCell) int { return compareRegionCell(c.key, k) })
		if ok && view.cells[i].bucket == bucket {
			return view.cells[i].group, true
		}
	}
	return recordGroup{}, false
}

func (view *recordSelection) matches(idx *regionIndex, center regionCell, globals []RoomRecord) bool {
	if view == nil || view.center != center || !sameRecordSlice(view.globalSource, globals) {
		return false
	}
	n := 0
	same := idx.visit(center, func(_ regionCell, bucket *regionBucket) bool {
		if n == len(view.cells) || view.cells[n].bucket != bucket {
			return false
		}
		n++
		return true
	})
	return same && n == len(view.cells)
}

// Remember at most two neighboring centers. Reuse only if every current cell
// still matches. Neither an expired field nor an expired area ever stays visible.
type regionViewCache struct {
	recent, neighbor *recordSelection
	delta            selectionDelta
}

func (cache *regionViewCache) find(idx *regionIndex, center regionCell, globals []RoomRecord) *recordSelection {
	if cache.recent.matches(idx, center, globals) {
		return cache.recent
	}
	if cache.neighbor.matches(idx, center, globals) {
		return cache.neighbor
	}
	return nil
}

func (cache *regionViewCache) remember(view *recordSelection) {
	last := cache.recent
	if last == view {
		return
	}
	if last != nil && last.center != view.center {
		c := last.center
		if c.space == view.center.space && c.x >= view.center.x-1 && c.x <= view.center.x+1 && c.z >= view.center.z-1 && c.z <= view.center.z+1 {
			cache.neighbor = last
		} else {
			cache.neighbor = nil
			cache.delta = selectionDelta{}
		}
	}
	cache.recent = view
}

func (r *Room) projectGroup(records []RoomRecord, actor ActorState) (recordGroup, bool) {
	var group recordGroup
	filtered := false
	count := 0
	for i, record := range records {
		if record.Owner != 0 {
			group.private = true
		}
		if !r.recordVisible(actor, record) {
			if !filtered {
				group.records = slices.Clone(records[:i])
				filtered = true
			}
			continue
		}
		group.bytes += int64(record.budgetSize())
		count++
		if group.bytes > MaxVisibleRecordBytes || count > MaxVisibleRecords {
			return recordGroup{}, false
		}
		if filtered {
			group.records = append(group.records, record)
		}
	}
	if !filtered {
		group.records = records
	}
	return group, true
}

func (r *Room) recordVisible(actor ActorState, record RoomRecord) bool {
	if record.Owner != 0 && record.Owner != actor.ID {
		return false
	}
	if r.visibleRecord == nil {
		return true
	}
	if _, graph := r.graphCollections[record.Collection]; graph {
		root, _, _ := strings.Cut(record.ID, ".")
		// The policy sees the same key for every record in this graph.
		return r.visibleRecord(actor, RoomRecord{Collection: record.Collection, ID: root, Owner: record.Owner})
	}
	record.projectionGeneration = 0
	return r.visibleRecord(actor, record)
}

func (r *Room) recordView(receiver ActorID, frame Frame) (*recordSelection, bool) {
	var index *regionIndex
	if r.latest != nil {
		index = r.latest.regions
	}
	if index == nil && len(frame.Records) == 0 {
		return emptySelection, true
	}
	actor, found := findControlledActor(frame.Actors, receiver)
	if !found {
		return emptySelection, true
	}
	var center regionCell
	var cache *regionViewCache
	var previous *recordSelection
	if index != nil {
		center = index.grid.cell(actor.Space, actor.X, actor.Z)
		// Custom visibility can depend on any authority input on this tick.
		if s := r.seats[receiver]; s != nil && r.visibleRecord == nil {
			cache = &s.regionView
			if v := cache.find(index, center, frame.Records); v != nil {
				cache.remember(v)
				return v, true
			}
			if v := r.publicRegions.find(index, center, frame.Records); v != nil {
				cache.remember(v)
				return v, true
			}
			previous = cache.recent
		}
	}
	view := &recordSelection{center: center, globalSource: frame.Records}
	if previous != nil && sameRecordSlice(previous.globalSource, frame.Records) {
		view.global = previous.global
	} else {
		var ok bool
		if view.global, ok = r.projectGroup(frame.Records, actor); !ok {
			return nil, false
		}
	}
	if !view.include(view.global) {
		return nil, false
	}
	fits := index.visit(center, func(key regionCell, bucket *regionBucket) bool {
		var group recordGroup
		if bucket.owners == 0 && r.visibleRecord == nil {
			group = recordGroup{records: bucket.records, bytes: bucket.bytes}
		} else {
			var ok bool
			if group, ok = previous.projectCell(key, bucket); !ok {
				if group, ok = r.projectGroup(bucket.records, actor); !ok {
					return false
				}
			}
		}
		if !view.include(group) {
			return false
		}
		view.cells = append(view.cells, selectedCell{key, bucket, group})
		return true
	})
	if !fits {
		return nil, false
	}
	if cache != nil {
		cache.remember(view)
		if !view.private {
			r.publicRegions.remember(view)
		}
	}
	return view, true
}

// A single ordered run can pass directly to the encoder. Multiple runs must
// be ordered across cells because a key can move between cells on this tick.
type recordRuns struct {
	values   []RoomRecord
	combined bool
}

func (runs *recordRuns) add(records []RoomRecord) {
	if len(records) == 0 {
		return
	}
	if len(runs.values) == 0 {
		runs.values = records
		return
	}
	if !runs.combined {
		both := make([]RoomRecord, len(runs.values), len(runs.values)+len(records))
		copy(both, runs.values)
		runs.values = both
		runs.combined = true
	}
	runs.values = append(runs.values, records...)
}

func (runs *recordRuns) ordered() []RoomRecord {
	if runs.combined {
		slices.SortFunc(runs.values, compareRecordKey)
	}
	return runs.values
}

type selectionDelta struct {
	from, to *recordSelection
	old, new []RoomRecord
}

func (delta *selectionDelta) candidates(from, to *recordSelection) ([]RoomRecord, []RoomRecord) {
	if delta.from == from && delta.to == to {
		return delta.old, delta.new
	}
	if delta.from == to && delta.to == from {
		return delta.new, delta.old
	}
	var old, next recordRuns
	if !sameRecordSlice(from.global.records, to.global.records) {
		old.add(from.global.records)
		next.add(to.global.records)
	}
	a, b := from.cells, to.cells
	for len(a) > 0 || len(b) > 0 {
		switch {
		case len(b) == 0 || len(a) > 0 && compareRegionCell(a[0].key, b[0].key) < 0:
			old.add(a[0].group.records)
			a = a[1:]
		case len(a) == 0 || compareRegionCell(a[0].key, b[0].key) > 0:
			next.add(b[0].group.records)
			b = b[1:]
		default:
			left, right := a[0], b[0]
			a, b = a[1:], b[1:]
			if sameRecordSlice(left.group.records, right.group.records) {
				continue
			}
			if right.bucket.previous == left.bucket.revision && sameRecordSlice(left.group.records, left.bucket.records) && sameRecordSlice(right.group.records, right.bucket.records) {
				old.add(right.bucket.before)
				next.add(right.bucket.after)
			} else {
				old.add(left.group.records)
				next.add(right.group.records)
			}
		}
	}
	*delta = selectionDelta{from, to, old.ordered(), next.ordered()}
	return delta.old, delta.new
}

func (view *recordSelection) ordered() []RoomRecord {
	var delta selectionDelta
	_, records := delta.candidates(emptySelection, view)
	return records
}
