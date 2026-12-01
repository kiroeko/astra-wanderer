package backend

import (
	"context"
	"database/sql"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

func (r *Rooms) watchesVisitorOwnerPresence() bool {
	for _, mode := range r.modes {
		if mode.RequireOnlineOwnerForVisitors {
			return r.store != nil && r.node.Role.AllowsRooms()
		}
	}
	return false
}

func (r *Rooms) endVisitsWithOfflineOwners(ctx context.Context) error {
	if !r.LeaseActive() {
		return nil
	}
	placements := r.placementSnapshot()
	rooms := make(map[string]bool)
	r.mu.RLock()
	for _, placed := range placements {
		if placed.room == nil || placed.personalWorld == "" {
			continue
		}
		id := placed.room.Name()
		if item, exists := r.items[id]; exists && item.owner != placed.account && r.modes[item.definition.Mode].RequireOnlineOwnerForVisitors {
			rooms[id] = true
		}
	}
	r.mu.RUnlock()
	if len(rooms) == 0 {
		return nil
	}
	incarnation := ""
	if r.directory != nil {
		incarnation = r.directory.incarnation
	}
	_, err := InTx(ctx, r.store, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, admission.EndVisitsWithOfflineOwnerTx(ctx, tx, slices.Sorted(maps.Keys(rooms)), r.node.ID, incarnation)
	})
	return err
}
