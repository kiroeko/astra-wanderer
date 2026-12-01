//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type spatialResident struct {
	WarmUntil   netcode.Tick
	ActiveUntil netcode.Tick
}

type spatialPrefetch struct {
	space   uint32
	targets []uint32
}

func (w *spatialExpedition) spaceAt(point spatial.Point) uint32 {
	if len(w.mapDef.Areas) != 0 {
		w.scratch = w.areas.query(spatial.Box{Min: point, Max: point}, w.scratch)
		for _, id := range w.scratch {
			if w.mapDef.Areas[id].Bounds.ContainsHalfOpen(point) {
				return id + 1
			}
		}
	}
	return 0
}

func (w *spatialExpedition) residencyPolicy(space uint32) spatial.ResidencyPolicy {
	if space != 0 {
		if policy := w.mapDef.Areas[space-1].Residency; policy != nil {
			return *policy
		}
	}
	return w.mapDef.Residency
}

func (w *spatialExpedition) residencyTicks(ms uint32) netcode.Tick {
	return netcode.Tick((uint64(ms)*uint64(w.config.TicksPerSecond) + 999) / 1000)
}

func (w *spatialExpedition) focus(position, previous spatial.Point, space uint32) {
	policy := w.residencyPolicy(space)
	steps := int64(w.residencyTicks(policy.LookaheadMS))
	delta := position.Sub(previous)
	ahead := func(step, behind, forward int32) int32 {
		return int32(max(-int64(behind), min(int64(forward), int64(step)*steps)))
	}
	limit := policy.LeadLimit
	lookahead := position.Add(spatial.Point{
		X: ahead(delta.X, limit.Horizontal, limit.Horizontal), Y: ahead(delta.Y, limit.Below, limit.Above),
		Z: ahead(delta.Z, limit.Horizontal, limit.Horizontal),
	})
	warm := policy.Warm.Bounds(position).Union(policy.Warm.Bounds(lookahead))
	active := policy.Active.Bounds(position)
	w.scratch = w.chunks.query(warm, w.scratch)
	for _, id := range w.scratch {
		if w.chunkSpaces[id] == space {
			w.wanted[id] = w.wanted[id] || policy.Active.Touches(position, w.mapDef.Chunks[id].Bounds)
		}
	}
	// Explicit links load a destination outside the movement envelope. Its
	// own observer may still demand simulation on the same tick.
	if len(w.links) != 0 {
		w.scratch = w.prefetch.query(spatial.Between(position, position), w.scratch)
		for _, id := range w.scratch {
			link := w.links[id]
			if link.space == space {
				for _, target := range link.targets {
					if _, found := w.wanted[target]; !found {
						w.wanted[target] = false
					}
				}
			}
		}
	}
	// Large tiles may overlap a focus even when their actors are far away.
	w.scratch = w.targets.query(active, w.scratch)
	for _, id := range w.scratch {
		chunk := w.guardChunk[id]
		if w.chunkSpaces[chunk] == space && policy.Active.Touches(position, w.mapDef.Body.Bounds(w.guards[id].Position)) {
			w.wantedGuards[id] = struct{}{}
			w.wanted[chunk] = true
		}
	}
}

func (w *spatialExpedition) updateResidency() {
	tick := w.state.Tick
	until := func(length netcode.Tick) netcode.Tick { return tick + min(length, ^netcode.Tick(0)-tick) }
	for id, active := range w.wanted {
		lease, resident := w.state.Resident[id]
		if !resident {
			w.loadChunk(id)
		}
		policy := w.residencyPolicy(w.chunkSpaces[id])
		grace := w.residencyTicks(policy.WarmGraceMS)
		if active {
			activeGrace := w.residencyTicks(policy.ActiveGraceMS)
			lease.ActiveUntil = until(activeGrace)
			grace += activeGrace
		}
		lease.WarmUntil = max(lease.WarmUntil, until(grace))
		w.state.Resident[id] = lease
	}
	for id, lease := range w.state.Resident {
		if tick > lease.WarmUntil {
			delete(w.state.Resident, id)
			for _, guard := range w.chunkGuards[id] {
				delete(w.warmActors, guard)
			}
		}
	}
	for id := range w.wantedGuards {
		w.state.GuardUntil[id] = w.state.Resident[w.guardChunk[id]].ActiveUntil
	}
	for id, until := range w.state.GuardUntil {
		if tick > until {
			delete(w.state.GuardUntil, id)
		}
	}
	w.refreshActive()
}

func (w *spatialExpedition) loadChunk(chunk uint32) {
	for _, id := range w.chunkGuards[chunk] {
		w.warmActors[id] = w.guardState(id)
	}
}

func (w *spatialExpedition) refreshActive() {
	clear(w.active)
	slots := w.config.MaxActors - w.config.MaxPlayers
	// Guard IDs are in authored order. Use it to make the
	// actor-capacity tie deterministic across checkpoint restore and replay.
	var live []uint32
	for id := range w.state.GuardUntil {
		live = append(live, id)
	}
	if len(live) > slots {
		slices.Sort(live)
		live = live[:slots]
	}
	for _, id := range live {
		w.active[id] = struct{}{}
	}
}
