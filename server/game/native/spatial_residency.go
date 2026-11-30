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

func (w *spatialExpedition) focus(position, previous spatial.Point) {
	radius, height := w.mapDef.SimRadius, w.mapDef.SimHeight
	delta := position.Sub(previous)
	ahead := func(step, reach int32) int32 { return max(-reach, min(reach, step*6)) }
	lookahead := position.Add(spatial.Point{
		X: ahead(delta.X, radius), Y: ahead(delta.Y, height*2), Z: ahead(delta.Z, radius),
	})
	// The path and turn buffer acquire gameplay data. A distant lookahead
	// never makes the guards participate in combat until the focus arrives.
	active := spatial.Between(position, position).Expand(radius, height, radius)
	w.scratch = w.chunks.query(spatial.Between(position, lookahead).Expand(radius, height, radius), w.scratch)
	for _, id := range w.scratch {
		w.wanted[id] = w.wanted[id] || w.mapDef.Chunks[id].Bounds.Intersects(active)
	}
	// Large tiles may overlap a focus even when their actors are far away.
	w.scratch = w.targets.query(active, w.scratch)
	for _, id := range w.scratch {
		w.wantedGuards[id] = struct{}{}
		w.wanted[w.guardChunk[id]] = true
	}
}

func (w *spatialExpedition) updateResidency() {
	tick := w.state.Tick
	grace := netcode.Tick(w.layout.InterestGrid().IdleGraceTicks)
	warmGrace := max(grace, netcode.Tick(w.mapDef.WarmGrace))
	for id, active := range w.wanted {
		lease, resident := w.state.Resident[id]
		if !resident {
			w.loadChunk(id)
		}
		lease.WarmUntil = tick + min(warmGrace, ^netcode.Tick(0)-tick)
		if active {
			lease.ActiveUntil = tick + min(grace, ^netcode.Tick(0)-tick)
		}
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
		w.state.GuardUntil[id] = tick + min(grace, ^netcode.Tick(0)-tick)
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
