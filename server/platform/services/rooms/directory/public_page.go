package directory

import (
	"context"
	"encoding/json"
	"time"
)

// PublicPage reads the same ordered room list and the earliest lease as
// measured by the same PostgreSQL statement. Only public parent rooms qualify.
func (r Repository) PublicPage(ctx context.Context, query SearchQuery) ([]RoomView, time.Time, error) {
	started := time.Now()
	statement, args := searchColumns(`r.snapshot, h.lease_until, statement_timestamp()`, "", query, roomSearchAnchor{})
	rows, err := r.db.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer rows.Close()
	rooms := make([]RoomView, 0)
	var expires time.Time
	for rows.Next() {
		var data []byte
		var lease, databaseNow time.Time
		if err := rows.Scan(&data, &lease, &databaseNow); err != nil {
			return nil, time.Time{}, err
		}
		var room RoomView
		if err := json.Unmarshal(data, &room); err != nil {
			return nil, time.Time{}, err
		}
		deadline := started.Add(lease.Sub(databaseNow))
		if expires.IsZero() || deadline.Before(expires) {
			expires = deadline
		}
		rooms = append(rooms, room)
	}
	return rooms, expires, rows.Err()
}
