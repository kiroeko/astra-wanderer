package backend

import (
	"context"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func WorldStateError(err error) error {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrNotFound
	case errors.Is(err, worlds.ErrInvalid):
		return ErrInvalid
	case errors.Is(err, worlds.ErrConflict):
		return ErrConflict
	default:
		return err
	}
}

func (s *Store) openWorld(ctx context.Context, owner, mode string, initial []byte) (worlds.Snapshot, error) {
	world, err := InTx(ctx, s, func(tx *sql.Tx) (worlds.Snapshot, error) {
		return worlds.OpenTx(ctx, tx, owner, mode, false, initial)
	})
	return world, WorldStateError(err)
}

func (s *Store) world(ctx context.Context, id string) (worlds.Snapshot, error) {
	world, err := worlds.Read(ctx, s.db, id)
	return world, WorldStateError(err)
}

func prepareRoomPublication(ctx context.Context, tx *sql.Tx, room *netcode.Room, initial worlds.Snapshot) error {
	if room.Closed() {
		return netcode.ErrRoomClosed
	}
	if initial.ID == "" {
		return nil
	}
	// A retired result may have committed while this runtime was built.
	// Refresh against the locked world before the room becomes routable.
	latest, err := worlds.ReadSharedTx(ctx, tx, initial.ID)
	if err != nil {
		return WorldStateError(err)
	}
	if latest.Revision > initial.Revision {
		return room.OfferWorldState(latest.Revision, latest.Data)
	}
	return nil
}

// Reconcile a committed revision after an interrupted request or failed reply.
// Database access stays on the maintenance loop, outside the simulation tick.
func (r *Rooms) refreshWorlds(ctx context.Context) error {
	r.mu.RLock()
	var active []roomInstance
	for _, item := range r.items {
		if item.worldID != "" && item.room.Occupancy().Connected > 0 {
			active = append(active, item)
		}
	}
	r.mu.RUnlock()
	var failures []error
	for _, item := range active {
		saved, err := r.store.world(ctx, item.worldID)
		if err == nil {
			err = item.room.OfferWorldState(saved.Revision, saved.Data)
		}
		if err != nil && !errors.Is(err, netcode.ErrRoomClosed) {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
