package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"

	netcode "github.com/kiroeko/astra-wanderer/server"
)

const persistedWorldFormat = 1

type persistedWorld struct {
	ID       string
	Revision uint64
	Data     json.RawMessage
}

const worldColumns = `id, revision, format_version, state_data`

func scanWorld(row rowScanner) (persistedWorld, error) {
	var world persistedWorld
	var format uint32
	var data []byte
	if err := row.Scan(&world.ID, &world.Revision, &format, &data); err != nil {
		if isMissing(err) {
			return persistedWorld{}, ErrNotFound
		}
		return persistedWorld{}, err
	}
	if format != persistedWorldFormat || world.Revision == 0 || len(data) > netcode.MaxWorldStateBytes {
		return persistedWorld{}, errors.New("invalid stored world format")
	}
	world.Data = data
	return world, nil
}

func (s *Store) openWorld(ctx context.Context, owner, mode string, initial []byte) (persistedWorld, error) {
	const query = `SELECT ` + worldColumns + ` FROM world_states WHERE owner_id = ? AND mode_key = ?`
	world, err := scanWorld(s.db.QueryRowContext(ctx, query, owner, mode))
	if !errors.Is(err, ErrNotFound) {
		return world, err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO world_states (id, owner_id, mode_key, format_version, state_data)
		VALUES (?, ?, ?, ?, ?)`, rand.Text(), owner, mode, persistedWorldFormat, initial)
	if err != nil && !errors.Is(duplicateRecord(err), ErrConflict) {
		return persistedWorld{}, err
	}
	return scanWorld(s.db.QueryRowContext(ctx, query, owner, mode))
}

func (s *Store) world(ctx context.Context, id string) (persistedWorld, error) {
	return scanWorld(s.db.QueryRowContext(ctx, `SELECT `+worldColumns+` FROM world_states WHERE id = ?`, id))
}

// Reconcile a committed revision after an interrupted request or failed reply.
// MySQL access stays on the maintenance loop, outside the simulation tick.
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
