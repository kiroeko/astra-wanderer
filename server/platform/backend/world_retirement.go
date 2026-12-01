package backend

import (
	"context"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

// Clean up the authoritative runtime first. A foreign key protects the saved
// world if its room is still held by a different host or is being published.
func (r *Rooms) reapRetiredWorlds(ctx context.Context, modes []string) error {
	ids, err := worlds.RetiredTemporaryIDs(ctx, r.store.db, modes, 64)
	if err != nil || len(ids) == 0 {
		return err
	}
	var failures []error
	for _, world := range ids {
		if err := r.closeLocalWorldRooms(ctx, world); err != nil {
			failures = append(failures, err)
			continue
		}
		if err := worlds.DeleteRetiredTemporary(ctx, r.store.db, world); err != nil && postgres.SQLState(err) != "23503" {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (r *Rooms) closeLocalWorldRooms(ctx context.Context, world string) error {
	r.mu.RLock()
	rooms := make([]string, 0, 1)
	for id, item := range r.items {
		if item.worldID == world && item.parentRoom == "" {
			rooms = append(rooms, id)
		}
	}
	r.mu.RUnlock()
	for _, room := range rooms {
		if err := r.Close(ctx, room, "", true); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}
