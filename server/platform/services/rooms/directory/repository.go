// Package directory owns the durable room projection and its authority fences.
package directory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

var (
	ErrInvalid      = errors.New("invalid request")
	ErrNotFound     = errors.New("record not found")
	ErrConflict     = errors.New("record already exists or has changed")
	ErrUnavailable  = errors.New("room host is unavailable")
	ErrForbidden    = errors.New("room access is denied")
	ErrUnauthorized = errors.New("seat login is unauthorized")
)

type Repository struct {
	db *sql.DB
}

func New(db *sql.DB) Repository { return Repository{db: db} }

type rowScanner interface{ Scan(...any) error }

func isMissing(err error) bool { return errors.Is(err, sql.ErrNoRows) }

const liveRoom = ` FROM hosted_rooms r JOIN room_hosts h ON h.id = r.host_id WHERE h.lease_until > statement_timestamp() AND r.recovery_ready`
const discoverableRoom = liveRoom + ` AND EXISTS (SELECT 1 FROM room_listings l WHERE l.room_id = r.id)`

func (r Repository) Get(ctx context.Context, id string) (RoomView, error) {
	return ScanRoom(r.db.QueryRowContext(ctx, `SELECT r.snapshot`+liveRoom+` AND r.id = $1`, id))
}

func (r Repository) ByRequest(ctx context.Context, owner, requestID string, request CreateRoom) (RoomView, error) {
	var snapshot, original []byte
	err := r.db.QueryRowContext(ctx, `SELECT r.snapshot, r.create_request`+liveRoom+
		` AND r.owner_id = $1 AND r.request_id = $2`, owner, requestID).Scan(&snapshot, &original)
	if isMissing(err) {
		return RoomView{}, ErrNotFound
	}
	if err != nil {
		return RoomView{}, err
	}
	var created CreateRoom
	if err := json.Unmarshal(original, &created); err != nil {
		return RoomView{}, err
	}
	if !SameRoomRequest(request, created) {
		return RoomView{}, ErrConflict
	}
	var room RoomView
	err = json.Unmarshal(snapshot, &room)
	return room, err
}

func ScanRoom(row rowScanner) (RoomView, error) {
	var data []byte
	if err := row.Scan(&data); err != nil {
		if isMissing(err) {
			return RoomView{}, ErrNotFound
		}
		return RoomView{}, err
	}
	var room RoomView
	err := json.Unmarshal(data, &room)
	return room, err
}

func (r Repository) ActiveWorld(ctx context.Context, owner, mode string) (RoomView, error) {
	const query = "SELECT r.snapshot" + liveRoom + " AND r.owner_id = $1 AND r.mode_key = $2 AND r.world_id IS NOT NULL AND r.parent_room_id IS NULL"
	return ScanRoom(r.db.QueryRowContext(ctx, query, owner, mode))
}

func (r Repository) OwnedPersonalRooms(ctx context.Context, owner string) ([]RoomView, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT r.snapshot`+liveRoom+` AND r.owner_id=$1 AND EXISTS (
		SELECT 1 FROM world_states w WHERE w.id=r.world_id AND w.personal AND w.retired_at IS NULL) ORDER BY r.id`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var views []RoomView
	for rows.Next() {
		view, err := ScanRoom(rows)
		if err != nil {
			return nil, err
		}
		views = append(views, view)
	}
	return views, rows.Err()
}

func (r Repository) HeldRoom(ctx context.Context, character string) (RoomView, error) {
	return ScanRoom(r.db.QueryRowContext(ctx, "SELECT r.snapshot"+liveRoom+
		" AND r.id = (SELECT room_id FROM hosted_seats WHERE character_id = $1)", character))
}

func (r Repository) Lookup(ctx context.Context, viewer string, ids []string) (map[string]RoomView, error) {
	const query = `SELECT r.snapshot` + discoverableRoom + ` AND r.id = ANY($1::varchar[])
		AND r.parent_room_id IS NULL AND (NOT r.unlisted OR (r.owner_id = $2 AND $2 <> ''))`
	rows, err := r.db.QueryContext(ctx, query, ids, viewer)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	views := make(map[string]RoomView, len(ids))
	for rows.Next() {
		view, err := ScanRoom(rows)
		if err != nil {
			return nil, err
		}
		views[view.ID] = view
	}
	return views, rows.Err()
}

func (r Repository) Host(ctx context.Context, id string) (Node, error) {
	var result Node
	err := r.db.QueryRowContext(ctx, `SELECT id, role, api_origin, udp_endpoint, direct_ip, udp_identity FROM room_hosts
		WHERE id = $1 AND lease_until > statement_timestamp()`, id).Scan(&result.ID, &result.Role, &result.API, &result.UDP, &result.DirectIP, &result.UDPIdentity)
	if errors.Is(err, sql.ErrNoRows) {
		return Node{}, ErrUnavailable
	}
	return result, err
}

func (r Repository) Hosts(ctx context.Context) ([]Node, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id, role, api_origin, udp_endpoint, direct_ip, udp_identity FROM room_hosts
		WHERE lease_until > statement_timestamp() ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]Node, 0)
	for rows.Next() {
		var node Node
		if err := rows.Scan(&node.ID, &node.Role, &node.API, &node.UDP, &node.DirectIP, &node.UDPIdentity); err != nil {
			return nil, err
		}
		result = append(result, node)
	}
	return result, rows.Err()
}

func duplicateRecord(err error) error {
	var state interface{ SQLState() string }
	if errors.As(err, &state) && state.SQLState() == "23505" {
		return ErrConflict
	}
	return err
}
