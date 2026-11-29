package directory

import (
	"context"
	"database/sql"
)

// Retain just enough directory state to recover room and seat ownership after
// lease expiry. A staged room keeps its checkpoint under the new incarnation.
const RoomRetainsCheckpoint = `EXISTS (SELECT 1 FROM hosted_room_checkpoints cp
	WHERE cp.room_id = r.id AND cp.tick >= r.checkpoint_min_tick AND cp.holder_incarnation = h.incarnation AND cp.recover_until > clock_timestamp())`

// LockHosts reads the IDs selected by the caller's locking query.
func LockHosts(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var locked []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		locked = append(locked, id)
	}
	return locked, rows.Err()
}
