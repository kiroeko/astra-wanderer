//go:build amd64 && (windows || (linux && cgo))

package native

import (
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type expeditionWorldObjects struct {
	active   map[string]bool
	visible  map[netcode.ChunkID]struct{}
	resident map[string]*expeditionMechanismProjection
	pending  *netcode.RegionUpdateQueue
}

type expeditionMechanismProjection struct {
	view   *exploration.WorldObjectsGraphMechanism
	binder *netcode.BoundStateGraph
	active bool
}

func (r *expeditionWorldObjects) step(layout *exploration.Layout, catalog *exploration.CollisionCatalog,
	state *netcode.WorldStateInput, visible map[netcode.ChunkID]struct{},
) ([]netcode.RegionChange, error) {
	if len(layout.WorldObjects) == 0 || (r.active == nil && state == nil) {
		return nil, nil
	}
	if r.resident == nil {
		r.resident = make(map[string]*expeditionMechanismProjection)
		r.pending = new(netcode.RegionUpdateQueue)
	}
	changed := make(map[string]struct{})
	mark := func(object exploration.WorldObject) { changed[object.Key] = struct{}{} }
	if state != nil {
		keys, err := exploration.ActiveWorldObjects(state.Data, layout.Key)
		if err != nil {
			return nil, err
		}
		active := make(map[string]bool, len(keys))
		for _, key := range keys {
			active[key] = true
		}
		for key := range r.active {
			if !active[key] {
				changed[key] = struct{}{}
			}
		}
		for key := range active {
			if !r.active[key] {
				changed[key] = struct{}{}
			}
		}
		r.active = active
	}
	for cell := range r.visible {
		if _, stays := visible[cell]; !stays {
			catalog.ForEachWorldObject(cell, mark)
		}
	}
	for cell := range visible {
		if _, was := r.visible[cell]; !was {
			catalog.ForEachWorldObject(cell, mark)
		}
	}
	r.visible = visible

	grid := catalog.Grid()
	for _, key := range slices.Sorted(maps.Keys(changed)) {
		object, known := catalog.WorldObject(key)
		if !known {
			continue
		}
		_, show := visible[grid.ChunkAt(0, object.Position.X, object.Position.Z)]
		published := r.resident[key]
		switch {
		case show && (published == nil || published.active != r.active[key]):
			r.pending.Schedule(key, false)
		case !show && published != nil:
			r.pending.Schedule(key, true)
		default:
			r.pending.Cancel(key)
		}
	}
	limit := netcode.RegionUpdateCost{Records: exploration.WorldObjectRecordsPerTick, Bytes: exploration.WorldObjectBytesPerTick}
	return r.pending.Flush(limit, func(key string, remove bool) (netcode.RegionUpdate, error) {
		return r.prepare(catalog, key, remove)
	})
}

func (r *expeditionWorldObjects) prepare(catalog *exploration.CollisionCatalog, key string, remove bool) (netcode.RegionUpdate, error) {
	entry := r.resident[key]
	if remove {
		update := entry.binder.PrepareRegionRemoval()
		commit := update.Commit
		update.Commit = func() {
			commit()
			delete(r.resident, key)
		}
		return update, nil
	}
	object, _ := catalog.WorldObject(key) // Only catalogued roots enter the queue.
	active := r.active[key]
	if entry == nil {
		view := object.MechanismView(catalog.WorldObjectGraphID(key), active)
		binder, err := view.BindStateGraph(0)
		if err != nil {
			return netcode.RegionUpdate{}, err
		}
		entry = &expeditionMechanismProjection{view: view, binder: binder}
	}
	entry.view.Active = active
	update, err := entry.binder.PrepareRegionUpdate(0, object.Position.X, object.Position.Z)
	if err != nil {
		return netcode.RegionUpdate{}, err
	}
	commit := update.Commit
	update.Commit = func() {
		commit()
		entry.active = active
		r.resident[key] = entry
	}
	return update, nil
}
