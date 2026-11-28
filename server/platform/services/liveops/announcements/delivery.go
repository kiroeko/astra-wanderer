package announcements

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"
)

const batchSize = 128

type notice struct {
	FormatVersion uint32     `json:"format_version"`
	Data          noticeData `json:"data"`
}

type noticeData struct {
	ID    string `json:"announcement_id"`
	Title string `json:"title"`
	Body  string `json:"body"`
}

// DeliverBatch claims an announcement and advances one bounded batch in tx.
// The inbox rows, wakeup revisions and cursor commit together.
func DeliverBatch(ctx context.Context, tx *sql.Tx, inboxTopicPrefix string) (bool, error) {
	var id int64
	var account, title, body, cursorID string
	var cutoff time.Time
	var cursorAt *time.Time
	err := tx.QueryRowContext(ctx, `SELECT id, COALESCE(account_id, ''), title, body, created_at, cursor_at, cursor_id
		FROM announcements WHERE completed_at IS NULL ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED`).
		Scan(&id, &account, &title, &body, &cutoff, &cursorAt, &cursorID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	announcementID := strconv.FormatInt(id, 10)
	payload, err := json.Marshal(notice{FormatVersion: 1, Data: noticeData{ID: announcementID, Title: title, Body: body}})
	if err != nil {
		return false, err
	}
	var selected, delivered int
	recipientBound := any(cutoff)
	recipientFilter := `WHERE created_at <= $1 AND (created_at, id) > (COALESCE($2::timestamptz, '-infinity'), $3)`
	if account != "" {
		recipientBound, recipientFilter = account, `WHERE id = $1`
	}
	// Use one extra candidate to detect exhaustion without creating another job.
	// Inserted recipients alone get a new inbox revision, and each account's
	// event key survives a soft delete.
	err = tx.QueryRowContext(ctx, `WITH candidates AS MATERIALIZED (
		SELECT id, created_at FROM accounts `+recipientFilter+` ORDER BY created_at, id LIMIT $4 + 1
	), recipients AS MATERIALIZED (
		SELECT id, created_at FROM candidates ORDER BY created_at, id LIMIT $4
	), inserted AS (
		INSERT INTO notifications (account_id, event_key, kind, body)
		SELECT id, $5, 'announcement', $6::jsonb FROM recipients ORDER BY id
		ON CONFLICT (account_id, event_key) DO NOTHING RETURNING account_id
	), woken AS (
		INSERT INTO live_topics (topic)
		SELECT $7 || account_id FROM inserted ORDER BY account_id
		ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1
	), last_recipient AS (
		SELECT id, created_at FROM recipients ORDER BY created_at DESC, id DESC LIMIT 1
	)
	SELECT (SELECT COUNT(*) FROM candidates), (SELECT COUNT(*) FROM inserted),
		COALESCE((SELECT created_at FROM last_recipient), $2),
		COALESCE((SELECT id FROM last_recipient), $3)`,
		recipientBound, cursorAt, cursorID, batchSize, "announcement:"+announcementID,
		payload, inboxTopicPrefix).Scan(&selected, &delivered, &cursorAt, &cursorID)
	if err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE announcements
		SET delivered = delivered + $2, cursor_at = $3, cursor_id = $4,
			completed_at = CASE WHEN $5 THEN statement_timestamp() ELSE NULL END
		WHERE id = $1`, id, delivered, cursorAt, cursorID, selected <= batchSize)
	return true, err
}
