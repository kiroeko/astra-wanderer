package backend

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func (s *Store) requireRoomAccount(ctx context.Context, account string) error {
	var active bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM accounts WHERE id = $1 AND deletion_requested_at IS NULL)`, account).Scan(&active)
	if err == nil && !active {
		return ErrForbidden
	}
	return err
}

// A retired account's in-memory seats are removed under the same gate as
// reservations. The durable placement rows are released after that removal.
func (r *Rooms) retireLocalAccount(ctx context.Context, account string) error {
	if r.network == nil {
		return nil
	}
	r.admitMu.Lock()
	defer r.admitMu.Unlock()
	var failures []error
	for id, placed := range r.placements {
		if placed.account != account {
			continue
		}
		placed.progress = nil // This account's checkpoint is being erased.
		r.placements[id] = placed
		if err := placed.room.Leave(ctx, id); err != nil && !errors.Is(err, netcode.ErrRoomClosed) {
			failures = append(failures, err)
			continue
		}
		if err := r.releaseSeat(ctx, placed.room.Name(), id); err != nil {
			failures = append(failures, err)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// Close subrooms before their owners' parent rooms.
	for _, child := range []bool{true, false} {
		for id, item := range r.items {
			if item.owner == account && (item.parentRoom != "") == child {
				if err := r.close(ctx, id, item); err != nil {
					failures = append(failures, err)
				}
			}
		}
	}
	return errors.Join(failures...)
}

const accountRoomFootprint = `r.owner_id = $1 OR r.world_id IN (SELECT id FROM world_states WHERE owner_id = $1)
	OR EXISTS (SELECT 1 FROM hosted_seats seat
	JOIN characters c ON c.id = seat.character_id WHERE seat.room_id = r.id AND c.account_id = $1)`

func (s *Store) deleteExpiredAccountPlacements(ctx context.Context, account string) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		result, err := tx.ExecContext(ctx, `WITH expired AS (
			SELECT h.id FROM room_hosts h WHERE h.lease_until <= clock_timestamp() AND EXISTS (
				SELECT 1 FROM hosted_rooms r WHERE r.host_id = h.id AND (`+accountRoomFootprint+`))
			ORDER BY h.id FOR UPDATE SKIP LOCKED
		) DELETE FROM hosted_rooms r USING expired h WHERE r.host_id = h.id AND (`+accountRoomFootprint+`)`, account)
		return struct{}{}, markLiveChange(ctx, tx, roomdirectory.Topic, result, err)
	})
	return err
}

func (s *Store) deletionRoomHosts(ctx context.Context, account string) ([]roomdirectory.Node, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT h.id, h.api_origin FROM room_hosts h WHERE h.lease_until > clock_timestamp()
		AND EXISTS (SELECT 1 FROM hosted_rooms r WHERE r.host_id = h.id AND (`+accountRoomFootprint+`)) ORDER BY h.id`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hosts []roomdirectory.Node
	for rows.Next() {
		var host roomdirectory.Node
		if err := rows.Scan(&host.ID, &host.API); err != nil {
			return nil, err
		}
		hosts = append(hosts, host)
	}
	return hosts, rows.Err()
}

const accountRetireRoomPath = "/internal/v1/accounts/"

func (a *API) registerAccountRoomCleanupRoute(d *roomDirectory) {
	a.handle("POST "+accountRetireRoomPath+"{account}/retire-room-access", func(w http.ResponseWriter, r *http.Request) error {
		if !d.authenticated(r) {
			return ErrForbidden
		}
		account := r.PathValue("account")
		if !ValidKey(account, 64) {
			return ErrInvalid
		}
		var pending bool
		if err := a.store.db.QueryRowContext(r.Context(), `SELECT EXISTS (SELECT 1 FROM accounts WHERE id = $1
			AND deletion_requested_at IS NOT NULL)`, account).Scan(&pending); err != nil {
			return err
		}
		if !pending {
			return ErrNotFound
		}
		return emptyResponse(w, a.rooms.retireLocalAccount(r.Context(), account))
	})
}

func (a *API) retireAccountRooms(ctx context.Context, account string) error {
	if err := a.rooms.retireLocalAccount(ctx, account); err != nil {
		return err
	}
	if err := a.store.deleteExpiredAccountPlacements(ctx, account); err != nil {
		return err
	}
	nodes, err := a.store.deletionRoomHosts(ctx, account)
	if err != nil {
		return err
	}
	nodes = slices.DeleteFunc(nodes, func(node roomdirectory.Node) bool { return node.ID == a.rooms.node.ID })
	for _, node := range nodes {
		if a.rooms.directory == nil {
			return roomdirectory.ErrUnavailable
		}
		_, err := hostCall[struct{}](ctx, a.rooms.directory, node, http.MethodPost, accountRetireRoomPath+account+"/retire-room-access", nil)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}
