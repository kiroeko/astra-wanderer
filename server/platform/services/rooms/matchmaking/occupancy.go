package matchmaking

import (
	"context"
	"database/sql"
	"time"
)

type QueueOccupancy struct {
	Mode               string   `json:"mode"`
	QueuedGroups       int      `json:"queued_groups"`
	InFlightGroups     int      `json:"in_flight_groups"`
	OldestQueueSeconds *float64 `json:"oldest_queue_seconds"`
}

func (r Repository) Occupancy(ctx context.Context) (map[string]QueueOccupancy, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT mode_key,
		COUNT(*) FILTER (WHERE match_state = 'queued'),
		COUNT(*) FILTER (WHERE match_state <> 'queued'),
		EXTRACT(EPOCH FROM (statement_timestamp() - MIN(created_at) FILTER (WHERE match_state = 'queued')))::double precision
		FROM match_tickets WHERE expires_at > statement_timestamp()
		AND match_state IN ('queued', 'confirming', 'preparing', 'allocating') GROUP BY mode_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	occupancy := make(map[string]QueueOccupancy)
	for rows.Next() {
		var key string
		var queued, inFlight int
		var oldest sql.NullFloat64
		if err := rows.Scan(&key, &queued, &inFlight, &oldest); err != nil {
			return nil, err
		}
		counts := QueueOccupancy{Mode: key, QueuedGroups: queued, InFlightGroups: inFlight}
		if oldest.Valid {
			age := max(0, oldest.Float64)
			counts.OldestQueueSeconds = &age
		}
		occupancy[key] = counts
	}
	return occupancy, rows.Err()
}

type OccupancyView struct {
	SampledAt time.Time        `json:"sampled_at"`
	Queues    []QueueOccupancy `json:"queues"`
}
