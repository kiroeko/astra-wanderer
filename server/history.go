package netcode

import (
	"slices"
	"sync"
)

type historyBuffer struct {
	mu     sync.RWMutex
	frames [][]ActorState
	latest Tick
}

func newHistory(rewindTicks uint32, initial Frame) *historyBuffer {
	history := &historyBuffer{frames: make([][]ActorState, rewindTicks+1)}
	history.frames[0] = initial.Actors
	return history
}

func (h *historyBuffer) append(tick Tick, frame Frame) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.frames[tick%Tick(len(h.frames))] = frame.Actors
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
	state, found := findActor(h.frames[sampled%Tick(len(h.frames))], actor)
	return state, sampled, found
}

func (h *historyBuffer) viewTick(tick Tick) Tick {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.clamp(tick)
}

func (h *historyBuffer) state() (Tick, []ActorState) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.latest, slices.Clone(h.frames[h.latest%Tick(len(h.frames))])
}
