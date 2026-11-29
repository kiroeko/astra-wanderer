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
	resident map[string]bool
	pending  map[string]bool
}

func (r *expeditionWorldObjects) step(layout *exploration.Layout, catalog *exploration.CollisionCatalog,
	state *netcode.WorldStateInput, visible map[netcode.ChunkID]struct{},
) ([]netcode.RegionChange, error) {
	if len(layout.WorldObjects) == 0 || (r.active == nil && state == nil) {
		return nil, nil
	}
	if r.pending == nil {
		r.pending = make(map[string]bool)
		r.resident = make(map[string]bool)
	}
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
				r.refreshVisible(layout, visible, key)
			}
		}
		for key := range active {
			if !r.active[key] {
				r.refreshVisible(layout, visible, key)
			}
		}
		r.active = active
	}
	for cell := range r.visible {
		if _, stays := visible[cell]; !stays {
			catalog.ForEachWorldObject(cell, func(object exploration.WorldObject) { r.pending[object.Key] = false })
		}
	}
	for cell := range visible {
		if _, was := r.visible[cell]; !was {
			catalog.ForEachWorldObject(cell, func(object exploration.WorldObject) { r.pending[object.Key] = true })
		}
	}
	r.visible = visible

	// A room can load many nearby objects at once. Page their revision so a
	// world state change cannot starve portal or projectile updates.
	const objectChangeBudget = 64
	var changes []netcode.RegionChange
	for _, key := range slices.Sorted(maps.Keys(r.pending)) {
		if len(changes) == objectChangeBudget {
			break
		}
		show := r.pending[key]
		wasActive, wasVisible := r.resident[key]
		delete(r.pending, key)
		switch {
		case show && (!wasVisible || wasActive != r.active[key]):
			object, _ := layout.WorldObject(key)
			change, err := object.RegionChange(r.active[key])
			if err != nil {
				return nil, err
			}
			changes = append(changes, change)
			r.resident[key] = r.active[key]
		case !show && wasVisible:
			changes = append(changes, netcode.RegionChange{
				Record: netcode.RoomRecord{Collection: exploration.WorldObjectCollection, ID: key}, Remove: true,
			})
			delete(r.resident, key)
		}
	}
	return changes, nil
}

func (r *expeditionWorldObjects) refreshVisible(layout *exploration.Layout, visible map[netcode.ChunkID]struct{}, key string) {
	if object, found := layout.WorldObject(key); found {
		position := object.Position
		if _, show := visible[layout.InterestGrid().ChunkAt(0, position.X, position.Z)]; show {
			r.pending[key] = true
		}
	}
}
