package netcode

import (
	"bytes"
	"slices"
	"sync"
)

type historyBuffer struct {
	mu      sync.RWMutex
	frames  []historyFrame
	latest  Tick
	regions *regionIndex
	// Only already-admitted buffered actions may look past the normal ring.
	bufferedActors []bufferedActorFrame
}

type historyFrame struct {
	actors  []ActorState
	records []RoomRecord
	// Entries before this tick's regional changes. A zero record marks an insertion.
	before map[regionRecordKey]regionEntry
}

type bufferedActorFrame struct {
	Tick   Tick
	Actors []ActorState
	valid  bool
}

func newHistory(rewindTicks uint32, initial Frame) *historyBuffer {
	history := &historyBuffer{frames: make([]historyFrame, rewindTicks+1), regions: newRegionIndex(initial.RegionGrid)}
	history.regions.apply(initial.RegionChanges, false)
	history.frames[0] = historyFrame{actors: initial.Actors, records: initial.Records}
	return history
}

// Return the canonical global slice used for this tick. Its identity is stable
// across equal outputs even when a world creates a fresh slice on every Step.
func (h *historyBuffer) append(tick Tick, frame Frame) []RoomRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	previous := h.frames[h.latest%Tick(len(h.frames))].records
	if slices.EqualFunc(previous, frame.Records, sameHistoricalRecord) {
		frame.Records = previous
	}
	before := h.regions.apply(frame.RegionChanges, true)
	slot := tick % Tick(len(h.frames))
	if len(h.bufferedActors) != 0 && tick >= Tick(len(h.frames)) {
		oldTick := tick - Tick(len(h.frames))
		h.bufferedActors[oldTick%Tick(len(h.bufferedActors))] = bufferedActorFrame{Tick: oldTick, Actors: h.frames[slot].actors, valid: true}
	}
	h.frames[slot] = historyFrame{actors: frame.Actors, records: frame.Records, before: before}
	h.latest = tick
	return frame.Records
}

func (h *historyBuffer) clamp(tick Tick) Tick {
	width := Tick(len(h.frames) - 1)
	tick = min(tick, h.latest)
	if h.latest > width {
		tick = max(tick, h.latest-width)
	}
	return tick
}

func (h *historyBuffer) ActorAt(tick Tick, actor ActorID) (ActorState, Tick, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	sampled := h.clamp(tick)
	state, found := findActor(h.frames[sampled%Tick(len(h.frames))].actors, actor)
	return state.clone(), sampled, found
}

func (h *historyBuffer) controlledAt(tick Tick, seat ActorID) (ActorState, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	sampled := h.clamp(tick)
	state, found := findControlledActor(h.frames[sampled%Tick(len(h.frames))].actors, seat)
	return state.clone(), found
}

func (h *historyBuffer) actorAtBuffered(tick Tick, id ActorID) (ActorState, Tick, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	frame, present := h.bufferedActorSample(tick)
	if !present {
		return ActorState{}, 0, false
	}
	actor, found := findActor(frame.Actors, id)
	return actor.clone(), tick, found
}

// Called under the history lock. The normal window has priority while an old
// frame still fits it, including during a before-publish checkpoint capture.
func (h *historyBuffer) bufferedActorSample(tick Tick) (bufferedActorFrame, bool) {
	if tick <= h.latest && h.latest-tick < Tick(len(h.frames)) {
		return bufferedActorFrame{Tick: tick, Actors: h.frames[tick%Tick(len(h.frames))].actors, valid: true}, true
	}
	if len(h.bufferedActors) != 0 {
		frame := h.bufferedActors[tick%Tick(len(h.bufferedActors))]
		if frame.valid && frame.Tick == tick {
			return frame, true
		}
	}
	return bufferedActorFrame{}, false
}

func (h *historyBuffer) RecordAt(tick Tick, collection, id string) (RoomRecord, Tick, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	sampled := h.clamp(tick)
	records := h.frames[sampled%Tick(len(h.frames))].records
	index, found := slices.BinarySearchFunc(records, RoomRecord{Collection: collection, ID: id}, compareRecordKey)
	var record RoomRecord
	if found {
		record = records[index]
	} else {
		record = h.regionAt(sampled, regionRecordKey{collection, id}).record
	}
	record.Data = slices.Clone(record.Data)
	record.projectionGeneration = 0 // Transport lifetime is private to the publishing room.
	return record, sampled, record.ID != ""
}

func (h *historyBuffer) RegionAt(tick Tick, collection, id string) (RegionChange, Tick, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	sampled := h.clamp(tick)
	entry := h.regionAt(sampled, regionRecordKey{collection, id})
	entry.record.Data = slices.Clone(entry.record.Data)
	entry.record.projectionGeneration = 0
	return RegionChange{Record: entry.record, Space: entry.cell.space, X: entry.x, Z: entry.z}, sampled, entry.record.ID != ""
}

// Called under the history lock. Undo only this key across the bounded window.
func (h *historyBuffer) regionAt(sampled Tick, key regionRecordKey) regionEntry {
	if h.regions == nil {
		return regionEntry{}
	}
	entry := h.regions.entries[key]
	for cursor := h.latest; cursor > sampled; cursor-- {
		if old, changed := h.frames[cursor%Tick(len(h.frames))].before[key]; changed {
			entry = old
		}
	}
	return entry
}

func sameHistoricalRecord(a, b RoomRecord) bool {
	return a.ID == b.ID && a.Collection == b.Collection && a.Owner == b.Owner && a.Incarnation == b.Incarnation &&
		a.projectionGeneration == b.projectionGeneration && bytes.Equal(a.Data, b.Data)
}

func (h *historyBuffer) state() (Tick, []ActorState) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	states := slices.Clone(h.frames[h.latest%Tick(len(h.frames))].actors)
	for i := range states {
		states[i] = states[i].clone()
	}
	return h.latest, states
}
