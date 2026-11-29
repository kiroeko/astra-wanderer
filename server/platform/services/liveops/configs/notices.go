package configs

import (
	"context"
	"database/sql"
	"maps"
	"slices"
)

// Scheduled changes wake watchers once they become effective. The queue flag,
// release and topic revision live in PostgreSQL so any host can deliver the notice.
func (s *Repository) ActivateDue(ctx context.Context) error {
	_, err := inTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		rows, err := tx.QueryContext(ctx, `SELECT id, config_key FROM config_releases
			WHERE notice_pending = TRUE AND effective_at <= statement_timestamp()
			ORDER BY effective_at, id LIMIT 128 FOR UPDATE SKIP LOCKED`)
		if err != nil {
			return struct{}{}, err
		}
		defer rows.Close()
		var ids []int64
		pending := make(map[string]struct{})
		for rows.Next() {
			var id int64
			var key string
			if err := rows.Scan(&id, &key); err != nil {
				return struct{}{}, err
			}
			ids = append(ids, id)
			pending[key] = struct{}{}
		}
		if err := rows.Err(); err != nil || len(ids) == 0 {
			return struct{}{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE config_releases SET notice_pending = FALSE WHERE id = ANY($1)`, ids); err != nil {
			return struct{}{}, err
		}
		for _, key := range slices.Sorted(maps.Keys(pending)) {
			if err := s.notify(ctx, tx, key); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, nil
	})
	return err
}
