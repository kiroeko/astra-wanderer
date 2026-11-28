package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"time"
)

type Notification struct {
	ID        uint64          `json:"id"`
	Kind      string          `json:"kind"`
	Data      json.RawMessage `json:"data"`
	ReadAt    *time.Time      `json:"read_at"`
	CreatedAt time.Time       `json:"created_at"`
}

func notify(ctx context.Context, tx *sql.Tx, account, key, kind string, data any) error {
	payload, err := json.Marshal(struct {
		FormatVersion uint32 `json:"format_version"`
		Data          any    `json:"data"`
	}{1, data})
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO notifications (account_id, event_key, kind, body) VALUES ($1, $2, $3, $4)
		ON CONFLICT (account_id, event_key) DO NOTHING`, account, key, kind, payload)
	return markLiveChange(ctx, tx, inboxTopic(account), result, err)
}

func (s *Store) Notifications(ctx context.Context, account string, after uint64, unread bool) ([]Notification, error) {
	if after > math.MaxInt64 {
		return []Notification{}, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, kind, body, read_at, created_at FROM notifications
		WHERE account_id = $1 AND id > $2 AND deleted_at IS NULL AND (NOT $3::boolean OR read_at IS NULL) ORDER BY id LIMIT 100`, account, after, unread)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := make([]Notification, 0)
	for rows.Next() {
		var item Notification
		var payload []byte
		if err := rows.Scan(&item.ID, &item.Kind, &payload, &item.ReadAt, &item.CreatedAt); err != nil {
			return nil, err
		}
		item.Data = json.RawMessage(payload)
		list = append(list, item)
	}
	return list, rows.Err()
}

func (s *Store) ReadNotification(ctx context.Context, account string, id uint64) error {
	if id > math.MaxInt64 {
		return nil
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		result, err := tx.ExecContext(ctx, `UPDATE notifications SET read_at = statement_timestamp()
			WHERE account_id = $1 AND id = $2 AND deleted_at IS NULL AND read_at IS NULL`, account, id)
		return struct{}{}, markLiveChange(ctx, tx, inboxTopic(account), result, err)
	})
	return err
}

// DeleteNotifications hides the recipient's selected entries and preserves their
// event keys so delivery retries cannot recreate a deleted notification.
func (s *Store) DeleteNotifications(ctx context.Context, account string, ids []uint64) error {
	if len(ids) < 1 || len(ids) > 100 {
		return ErrInvalid
	}
	selected := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id == 0 {
			return ErrInvalid
		}
		if id <= math.MaxInt64 {
			selected = append(selected, int64(id))
		}
	}
	if len(selected) == 0 {
		return nil
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		result, err := tx.ExecContext(ctx, `UPDATE notifications SET deleted_at = statement_timestamp()
			WHERE account_id = $1 AND deleted_at IS NULL AND id = ANY($2::bigint[])`, account, selected)
		return struct{}{}, markLiveChange(ctx, tx, inboxTopic(account), result, err)
	})
	return err
}
