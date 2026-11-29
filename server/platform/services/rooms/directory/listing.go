package directory

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
)

// RoomListingUpdate changes a room's discovery settings. Nil leaves the
// field unchanged. A non-nil Labels map replaces the complete label set.
type RoomListingUpdate struct {
	Labels   map[string]string `json:"labels"`
	Unlisted *bool             `json:"unlisted,omitempty"`
}

func (u RoomListingUpdate) Apply(definition CreateRoom) CreateRoom {
	if u.Labels != nil {
		definition.Labels = maps.Clone(u.Labels)
	}
	if u.Unlisted != nil {
		definition.Unlisted = *u.Unlisted
	}
	return definition
}

func (r Repository) UpdateListing(ctx context.Context, host, incarnation, id string, update RoomListingUpdate) (CreateRoom, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return CreateRoom{}, err
	}
	defer tx.Rollback()
	next, err := r.UpdateListingTx(ctx, tx, host, incarnation, id, update)
	if err != nil {
		return CreateRoom{}, err
	}
	if err := tx.Commit(); err != nil {
		return CreateRoom{}, err
	}
	return next, nil
}

// UpdateListingTx applies the listing and its live revision in the caller's
// transaction.
func (r Repository) UpdateListingTx(ctx context.Context, tx *sql.Tx, host, incarnation, id string, update RoomListingUpdate) (CreateRoom, error) {
	// Use the committed listing as the base for a partial update. This
	// also makes a retry safe when a previous commit lost its response.
	current, err := ScanRoom(tx.QueryRowContext(ctx, `SELECT r.snapshot`+LiveRoom+
		` AND r.id = $1 AND h.id = $2 AND h.incarnation = $3 FOR UPDATE OF r`, id, host, incarnation))
	if err == ErrNotFound {
		return CreateRoom{}, ErrUnavailable
	}
	if err != nil {
		return CreateRoom{}, err
	}
	next := update.Apply(current.CreateRoom)
	if SameRoomRequest(next, current.CreateRoom) {
		return next, nil
	}
	// Replacing the top-level labels object also clears keys omitted
	// by the new declaration.
	labels := next.Labels
	if labels == nil {
		labels = map[string]string{}
	}
	encoded, err := json.Marshal(labels)
	if err != nil {
		return CreateRoom{}, err
	}
	result, err := tx.ExecContext(ctx, `UPDATE hosted_rooms r
		SET unlisted = $1, snapshot = r.snapshot || jsonb_build_object('unlisted', $1::boolean, 'labels', $2::jsonb)
		FROM room_hosts h WHERE h.id = r.host_id AND r.id = $3 AND h.id = $4 AND h.incarnation = $5
		AND h.lease_until > clock_timestamp()`, next.Unlisted, string(encoded), id, host, incarnation)
	if err != nil {
		return CreateRoom{}, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return CreateRoom{}, err
	}
	if changed != 1 {
		return CreateRoom{}, ErrUnavailable
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO live_topics (topic) VALUES ($1) ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1", Topic); err != nil {
		return CreateRoom{}, err
	}
	return next, nil
}
