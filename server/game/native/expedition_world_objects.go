//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"maps"
	"slices"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type expeditionWorldObjects struct {
	active   map[string]bool
	visible  map[netcode.ChunkID]struct{}
	resident map[string]*expeditionMechanismProjection
	doors    map[string]bool
	pending  *netcode.RegionUpdateQueue
}

// Authored keys cannot contain a NUL. Door records and lever graphs share a
// publication budget but use independent queue keys and visibility.
const doorQueuePrefix = "\x00"

type expeditionMechanismProjection struct {
	view   *exploration.WorldObjectsGraphMechanism
	binder *netcode.BoundStateGraph
	active bool
}

type mechanismProjectionSource interface {
	WorldObject(string) (exploration.WorldObject, bool)
	WorldObjectGraphID(string) string
	WorldObjectSpace(exploration.WorldObject) uint32
	ForEachWorldObject(netcode.ChunkID, func(exploration.WorldObject))
}

func (r *expeditionWorldObjects) applyState(layout *exploration.Layout, catalog *exploration.CollisionCatalog,
	state *netcode.WorldStateInput) (map[string]struct{}, bool, error) {
	if len(layout.WorldObjects) == 0 || state == nil {
		return nil, false, nil
	}
	if r.resident == nil {
		r.resident = make(map[string]*expeditionMechanismProjection)
		r.doors = make(map[string]bool)
		r.pending = new(netcode.RegionUpdateQueue)
	}
	active, err := exploration.OpenMechanisms(state.Data, layout.Key)
	if err != nil {
		return nil, false, err
	}
	changed := make(map[string]struct{})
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
	doorsChanged := false
	for _, key := range slices.Sorted(maps.Keys(changed)) {
		if catalog != nil && catalog.DefinesPuzzleDoor(key) {
			doorsChanged = true
			if active[key] == r.doors[key] {
				r.pending.Cancel(doorQueuePrefix + key)
			} else {
				r.pending.Schedule(doorQueuePrefix+key, !active[key])
			}
		}
	}
	return changed, doorsChanged, nil
}

func (r *expeditionWorldObjects) publish(source mechanismProjectionSource, catalog *exploration.CollisionCatalog,
	grid netcode.RecordGrid, visible map[netcode.ChunkID]struct{}, changed map[string]struct{}) ([]netcode.RegionChange, error) {
	if r.active == nil {
		return nil, nil
	}
	if changed == nil {
		changed = make(map[string]struct{})
	}
	mark := func(object exploration.WorldObject) { changed[object.Key] = struct{}{} }
	for cell := range r.visible {
		if _, stays := visible[cell]; !stays {
			source.ForEachWorldObject(cell, mark)
		}
	}
	for cell := range visible {
		if _, was := r.visible[cell]; !was {
			source.ForEachWorldObject(cell, mark)
		}
	}
	r.visible = visible

	for _, key := range slices.Sorted(maps.Keys(changed)) {
		object, known := source.WorldObject(key)
		if !known {
			continue
		}
		_, show := visible[grid.ChunkAt(source.WorldObjectSpace(object), object.Position.X, object.Position.Z)]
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
		return r.prepare(source, catalog, key, remove)
	})
}

func (r *expeditionWorldObjects) prepare(source mechanismProjectionSource, catalog *exploration.CollisionCatalog,
	key string, remove bool) (netcode.RegionUpdate, error) {
	if door, ok := strings.CutPrefix(key, doorQueuePrefix); ok {
		return netcode.RegionUpdate{Changes: catalog.AppendDoorChanges(nil, door, !remove), Commit: func() {
			if remove {
				delete(r.doors, door)
			} else {
				r.doors[door] = true
			}
		}}, nil
	}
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
	object, _ := source.WorldObject(key) // Only catalogued roots enter the queue.
	active := r.active[key]
	if entry == nil {
		view := object.MechanismView(source.WorldObjectGraphID(key), active)
		binder, err := view.BindStateGraph(0)
		if err != nil {
			return netcode.RegionUpdate{}, err
		}
		entry = &expeditionMechanismProjection{view: view, binder: binder}
	}
	entry.view.Active = active
	update, err := entry.binder.PrepareRegionUpdate(source.WorldObjectSpace(object), object.Position.X, object.Position.Z)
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
