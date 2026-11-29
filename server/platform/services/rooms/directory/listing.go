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

// UpdateListingTx applies the listing in the caller's transaction.
func (r Repository) UpdateListingTx(ctx context.Context, tx *sql.Tx, host, incarnation, id string, update RoomListingUpdate) (CreateRoom, error) {
	view, err := r.UpdateSettingsTx(ctx, tx, host, incarnation, id, &update, nil)
	return view.CreateRoom, err
}

// UpdateSettingsTx publishes the discovery and admission changes as one room
// revision while holding only the affected room's row lock.
func (r Repository) UpdateSettingsTx(ctx context.Context, tx *sql.Tx, host, incarnation, id string,
	listing *RoomListingUpdate, occupancy *Occupancy,
) (RoomView, error) {
	current, err := ScanRoom(tx.QueryRowContext(ctx, `SELECT r.snapshot`+LiveRoom+
		` AND r.id = $1 AND h.id = $2 AND h.incarnation = $3 FOR UPDATE OF r`, id, host, incarnation))
	if err == ErrNotFound {
		return RoomView{}, ErrUnavailable
	}
	if err != nil {
		return RoomView{}, err
	}

	next := current
	if listing != nil {
		next.CreateRoom = listing.Apply(current.CreateRoom)
	}
	if occupancy != nil {
		next.Accepting, next.Capacity, next.ReservationSeconds = occupancy.Accepting, occupancy.Capacity, occupancy.ReservationSeconds
		next.Connected, next.Reconnecting, next.Reserved = occupancy.Connected, occupancy.Reconnecting, occupancy.Reserved
	}
	if SameRoomRequest(next.CreateRoom, current.CreateRoom) && RoomOccupancy(next) == RoomOccupancy(current) {
		return next, nil
	}
	if next.Labels == nil {
		next.Labels = map[string]string{}
	}
	// Always replace the labels object rather than merging keys into it.
	policy, err := json.Marshal(struct {
		Occupancy
		Unlisted bool              `json:"unlisted"`
		Labels   map[string]string `json:"labels"`
	}{RoomOccupancy(next), next.Unlisted, next.Labels})
	if err != nil {
		return RoomView{}, err
	}
	result, err := tx.ExecContext(ctx, `UPDATE hosted_rooms r SET unlisted = $1, snapshot = r.snapshot || $2::jsonb
		FROM room_hosts h WHERE h.id = r.host_id AND r.id = $3 AND h.id = $4 AND h.incarnation = $5
		AND h.lease_until > clock_timestamp() AND r.recovery_ready`, next.Unlisted, string(policy), id, host, incarnation)
	if err != nil {
		return RoomView{}, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return RoomView{}, err
	}
	if changed != 1 {
		return RoomView{}, ErrUnavailable
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO live_topics (topic) VALUES ($1) ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1", Topic); err != nil {
		return RoomView{}, err
	}
	return next, nil
}
