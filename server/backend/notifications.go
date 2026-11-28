package backend

import (
	"context"
	"database/sql"
	"encoding/json"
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
	result, err := tx.ExecContext(ctx, `INSERT INTO notifications (account_id, event_key, kind, body) VALUES (?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE event_key = event_key`, account, key, kind, payload)
	return markLiveChange(ctx, tx, inboxTopic(account), result, err)
}

func (s *Store) Notifications(ctx context.Context, account string, after uint64, unread bool) ([]Notification, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, kind, body, read_at, created_at FROM notifications
		WHERE account_id = ? AND id > ? AND (? = FALSE OR read_at IS NULL) ORDER BY id LIMIT 100`, account, after, unread)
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
	_, err := withTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		result, err := tx.ExecContext(ctx, `UPDATE notifications SET read_at = COALESCE(read_at, UTC_TIMESTAMP(6))
			WHERE account_id = ? AND id = ?`, account, id)
		return struct{}{}, markLiveChange(ctx, tx, inboxTopic(account), result, err)
	})
	return err
}
