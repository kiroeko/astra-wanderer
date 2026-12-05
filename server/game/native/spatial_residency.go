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

type spatialPrewarm struct {
	space   uint32
	targets []uint32
}

func (w *spatialExpedition) spaceAt(point spatial.Point) uint32 {
	areas := w.mapDef.Simulation.Areas
	if len(areas) != 0 {
		w.scratch = w.areas.query(spatial.Box{Min: point, Max: point}, w.scratch)
		for _, id := range w.scratch {
			if areas[id].Bounds.ContainsHalfOpen(point) {
				return id + 1
			}
		}
	}
	return 0
}

func (w *spatialExpedition) residencyPolicy(space uint32) spatial.ResidencyPolicy {
	simulation := &w.mapDef.Simulation
	if space != 0 {
		if policy := simulation.Areas[space-1].Residency; policy != nil {
			return *policy
		}
	}
	return simulation.Residency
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
	w.scratch = w.regions.query(warm, w.scratch)
	for _, id := range w.scratch {
		if w.regionSpaces[id] == space {
			w.wanted[id] = w.wanted[id] || policy.Active.Touches(position, w.mapDef.Simulation.Regions[id].Bounds)
		}
	}
	// Explicit links load a destination outside the movement envelope. Its
	// own observer may still demand simulation on the same tick.
	if len(w.links) != 0 {
		w.scratch = w.prewarm.query(spatial.Between(position, position), w.scratch)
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
	// A region can overlap the focus while some of its guards remain distant.
	w.scratch = w.targets.query(active, w.scratch)
	for _, id := range w.scratch {
		region := w.guardRegion[id]
		if w.allowsSpatialGuard(id) && w.regionSpaces[region] == space && policy.Active.Touches(position, w.mapDef.Body.Bounds(w.guards[id].Position)) {
			w.wantedGuards[id] = struct{}{}
			w.wanted[region] = true
		}
	}
}

func (w *spatialExpedition) updateResidency() {
	tick := w.state.Tick
	until := func(length netcode.Tick) netcode.Tick { return tick + min(length, ^netcode.Tick(0)-tick) }
	for id, active := range w.wanted {
		lease, resident := w.state.Resident[id]
		if !resident {
			w.loadRegion(id)
		}
		policy := w.residencyPolicy(w.regionSpaces[id])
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
			for _, guard := range w.regionGuards[id] {
				delete(w.warmActors, guard)
			}
		}
	}
	for id := range w.wantedGuards {
		w.state.GuardUntil[id] = w.state.Resident[w.guardRegion[id]].ActiveUntil
	}
	for id, until := range w.state.GuardUntil {
		if tick > until {
			delete(w.state.GuardUntil, id)
		}
	}
	w.refreshActive()
}

func (w *spatialExpedition) loadRegion(region uint32) {
	for _, id := range w.regionGuards[region] {
		if !w.allowsSpatialGuard(id) {
			continue
		}
		w.refreshSpatialGuard(id)
		w.warmActors[id] = w.guardState(id)
	}
}

func (w *spatialExpedition) refreshActive() {
	clear(w.active)
	slots := w.config.MaxActors - SpatialExpeditionBodies(w.config.MaxPlayers, w.layout)
	// Guard IDs are in authored order. Use it to make the
	// actor-capacity tie deterministic across checkpoint restore and replay.
	var live []uint32
	for id := range w.state.GuardUntil {
		if w.allowsSpatialGuard(id) {
			live = append(live, id)
		}
	}
	if len(live) > slots {
		slices.Sort(live)
		live = live[:slots]
	}
	for _, id := range live {
		if w.refreshSpatialGuard(id) {
			w.warmActors[id] = w.guardState(id)
		}
		if _, present := w.warmActors[id]; !present {
			w.warmActors[id] = w.guardState(id)
		}
		w.active[id] = struct{}{}
	}
}

func (w *spatialExpedition) activateWholeDungeon() {
	const retained = ^netcode.Tick(0)
	for region, guards := range w.regionGuards {
		id := uint32(region)
		w.loadRegion(id)
		w.state.Resident[id] = spatialResident{WarmUntil: retained, ActiveUntil: retained}
		for _, guard := range guards {
			w.state.GuardUntil[guard] = retained
		}
	}
	w.refreshActive()
}
