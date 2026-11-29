package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const persistedWorldFormat = 1

type WorldSnapshot struct {
	ID       string
	Revision uint64
	Data     json.RawMessage
}

const worldColumns = `id, revision, format_version, state_data`

func scanWorld(row rowScanner) (WorldSnapshot, error) {
	var world WorldSnapshot
	var format uint32
	var data []byte
	if err := row.Scan(&world.ID, &world.Revision, &format, &data); err != nil {
		if IsMissing(err) {
			return WorldSnapshot{}, ErrNotFound
		}
		return WorldSnapshot{}, err
	}
	if format != persistedWorldFormat || world.Revision == 0 || len(data) > netcode.MaxWorldStateBytes {
		return WorldSnapshot{}, errors.New("invalid stored world format")
	}
	world.Data = data
	return world, nil
}

func (s *Store) openWorld(ctx context.Context, owner, mode string, initial []byte) (WorldSnapshot, error) {
	const query = `SELECT ` + worldColumns + ` FROM world_states WHERE owner_id = $1 AND mode_key = $2`
	world, err := scanWorld(s.db.QueryRowContext(ctx, query, owner, mode))
	if !errors.Is(err, ErrNotFound) {
		return world, err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO world_states (id, owner_id, mode_key, format_version, state_data)
		VALUES ($1, $2, $3, $4, $5) ON CONFLICT (owner_id, mode_key) DO NOTHING`, rand.Text(), owner, mode, persistedWorldFormat, initial)
	if err != nil {
		return WorldSnapshot{}, err
	}
	return scanWorld(s.db.QueryRowContext(ctx, query, owner, mode))
}

func (s *Store) world(ctx context.Context, id string) (WorldSnapshot, error) {
	return scanWorld(s.db.QueryRowContext(ctx, `SELECT `+worldColumns+` FROM world_states WHERE id = $1`, id))
}

func prepareRoomPublication(ctx context.Context, tx *sql.Tx, room *netcode.Room, initial WorldSnapshot) error {
	if room.Closed() {
		return netcode.ErrRoomClosed
	}
	if initial.ID == "" {
		return nil
	}
	// A retired result may have committed while this runtime was built.
	// Refresh against the locked world before the room becomes routable.
	latest, err := scanWorld(tx.QueryRowContext(ctx, `SELECT `+worldColumns+` FROM world_states WHERE id = $1 FOR SHARE`, initial.ID))
	if err != nil {
		return err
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
