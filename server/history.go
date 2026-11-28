package netcode

import (
	"bytes"
	"slices"
	"sync"
)

type historyBuffer struct {
	mu     sync.RWMutex
	frames []historyFrame
	latest Tick
}

type historyFrame struct {
	actors  []ActorState
	records []RoomRecord
}

func newHistory(rewindTicks uint32, initial Frame) *historyBuffer {
	history := &historyBuffer{frames: make([]historyFrame, rewindTicks+1)}
	history.frames[0] = historyFrame{initial.Actors, initial.Records}
	return history
}

func (h *historyBuffer) append(tick Tick, frame Frame) {
	h.mu.Lock()
	defer h.mu.Unlock()
	previous := h.frames[h.latest%Tick(len(h.frames))].records
	if slices.EqualFunc(previous, frame.Records, sameHistoricalRecord) {
		frame.Records = previous
	}
	h.frames[tick%Tick(len(h.frames))] = historyFrame{frame.Actors, frame.Records}
	h.latest = tick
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
	return state, sampled, found
}

func (h *historyBuffer) RecordAt(tick Tick, collection, id string) (RoomRecord, Tick, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	sampled := h.clamp(tick)
	records := h.frames[sampled%Tick(len(h.frames))].records
	index, found := slices.BinarySearchFunc(records, RoomRecord{Collection: collection, ID: id}, compareRecordKey)
	if !found {
		return RoomRecord{}, sampled, false
	}
	record := records[index]
	record.Data = slices.Clone(record.Data)
	return record, sampled, true
}

func sameHistoricalRecord(a, b RoomRecord) bool {
	return a.ID == b.ID && a.Collection == b.Collection && a.Owner == b.Owner && bytes.Equal(a.Data, b.Data)
}

func (h *historyBuffer) viewTick(tick Tick) Tick {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.clamp(tick)
}

func (h *historyBuffer) state() (Tick, []ActorState) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.latest, slices.Clone(h.frames[h.latest%Tick(len(h.frames))].actors)
}
