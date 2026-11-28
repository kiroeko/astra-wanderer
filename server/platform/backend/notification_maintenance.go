package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"strings"
)

const maxNotificationTargets = 100

type NotificationRef struct {
	AccountID string `json:"account_id"`
	ID        uint64 `json:"id"`
}

type NotificationEntry struct {
	AccountID string `json:"account_id"`
	Notification
}

// NotificationCorrection replaces the object carried by a business notice.
type NotificationCorrection struct {
	NotificationRef
	Data json.RawMessage `json:"data"`
}

const notificationTargets = `
	SELECT DISTINCT account_id, id FROM jsonb_to_recordset($1::jsonb) AS input(account_id text, id bigint)`

func validNotificationRef(ref NotificationRef) bool {
	return ValidKey(ref.AccountID, 64) && ref.ID > 0 && ref.ID <= math.MaxInt64
}

func encodeNotificationTargets(refs []NotificationRef) ([]byte, error) {
	if len(refs) > maxNotificationTargets {
		return nil, ErrInvalid
	}
	for _, ref := range refs {
		if !validNotificationRef(ref) {
			return nil, ErrInvalid
		}
	}
	return json.Marshal(refs)
}

// NotificationsByID reads existing, visible notices for explicit recipients,
// ordered by their numeric IDs. Missing, mismatched and deleted IDs are omitted.
func (s *Store) NotificationsByID(ctx context.Context, refs []NotificationRef) ([]NotificationEntry, error) {
	if len(refs) == 0 {
		return []NotificationEntry{}, nil
	}
	targets, err := encodeNotificationTargets(refs)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `WITH targets AS (`+notificationTargets+`)
		SELECT n.account_id, n.id, n.kind, n.body, n.read_at, n.created_at
		FROM targets t JOIN notifications n ON n.id = t.id AND n.account_id = t.account_id
		WHERE n.deleted_at IS NULL ORDER BY n.id`, targets)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make([]NotificationEntry, 0, len(refs))
	for rows.Next() {
		var entry NotificationEntry
		if err := rows.Scan(&entry.AccountID, &entry.ID, &entry.Kind, &entry.Data, &entry.ReadAt, &entry.CreatedAt); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

// DeleteNotificationsByID hides visible exact matches in one commit. It keeps
// event keys and read timestamps, so retried delivery cannot recreate a notice.
func (s *Store) DeleteNotificationsByID(ctx context.Context, refs []NotificationRef) (int, error) {
	if len(refs) == 0 {
		return 0, nil
	}
	targets, err := encodeNotificationTargets(refs)
	if err != nil {
		return 0, err
	}
	return s.deleteNotificationTargets(ctx, targets)
}

const wakeChangedInboxes = `,
	woken AS (
		INSERT INTO live_topics (topic)
		SELECT $2 || account_id FROM written GROUP BY account_id ORDER BY account_id
		ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1
	)
	SELECT count(*) FROM written`

func (s *Store) deleteNotificationTargets(ctx context.Context, targets []byte) (int, error) {
	var changed int
	err := s.db.QueryRowContext(ctx, `WITH targets AS (`+notificationTargets+`),
		locked AS MATERIALIZED (
			SELECT n.id FROM targets t JOIN notifications n ON n.id = t.id AND n.account_id = t.account_id
			WHERE n.deleted_at IS NULL ORDER BY n.id FOR UPDATE OF n
		), written AS (
			UPDATE notifications n SET deleted_at = statement_timestamp()
			FROM locked l WHERE n.id = l.id RETURNING n.account_id
		)`+wakeChangedInboxes, targets, inboxTopic("")).Scan(&changed)
	return changed, err
}

// CorrectNotifications replaces the data object of each selected business
// notice in one transaction. Missing/deleted targets abort the entire batch;
// native notice envelopes, delivery keys and read timestamps are preserved.
func (s *Store) CorrectNotifications(ctx context.Context, input []NotificationCorrection) (int, error) {
	if len(input) == 0 {
		return 0, nil
	}
	if len(input) > maxBusinessNotificationBatch {
		return 0, ErrInvalid
	}
	corrections := make([]NotificationCorrection, 0, len(input))
	refs := make([]NotificationRef, 0, len(input))
	seen := make(map[uint64]bool, len(input))
	var bytesUsed int
	for _, correction := range input {
		if !validNotificationRef(correction.NotificationRef) || seen[correction.ID] {
			return 0, ErrInvalid
		}
		seen[correction.ID] = true
		data, err := normalizeNotificationData(correction.Data)
		if err != nil {
			return 0, err
		}
		bytesUsed += len(correction.AccountID) + len(data)
		if bytesUsed > maxBusinessNotificationBytes {
			return 0, ErrInvalid
		}
		refs = append(refs, correction.NotificationRef)
		corrections = append(corrections, NotificationCorrection{correction.NotificationRef, data})
	}
	encoded, err := json.Marshal(corrections)
	if err != nil {
		return 0, err
	}
	targets, err := json.Marshal(refs)
	if err != nil {
		return 0, err
	}
	return InTx(ctx, s, func(tx *sql.Tx) (int, error) {
		if err := lockCorrectableNotifications(ctx, tx, targets, len(corrections)); err != nil {
			return 0, err
		}
		var changed int
		err := tx.QueryRowContext(ctx, `WITH written AS (
			UPDATE notifications n SET body = jsonb_set(n.body, '{data}', t.data, false)
			FROM jsonb_to_recordset($1::jsonb) AS t(account_id text, id bigint, data jsonb)
			WHERE n.id = t.id AND n.account_id = t.account_id AND n.body->'data' IS DISTINCT FROM t.data
			RETURNING n.account_id
		)`+wakeChangedInboxes, encoded, inboxTopic("")).Scan(&changed)
		return changed, notificationWriteError(err)
	})
}

func lockCorrectableNotifications(ctx context.Context, tx *sql.Tx, targets []byte, expected int) error {
	rows, err := tx.QueryContext(ctx, `WITH targets AS (`+notificationTargets+`)
		SELECT n.event_key, COALESCE(n.body->'format_version' = '1'::jsonb AND jsonb_typeof(n.body->'data') = 'object', false)
		FROM targets t JOIN notifications n ON n.id = t.id AND n.account_id = t.account_id
		WHERE n.deleted_at IS NULL ORDER BY n.id FOR UPDATE OF n`, targets)
	if err != nil {
		return err
	}
	defer rows.Close()
	var count int
	editable, wellFormed := true, true
	for rows.Next() {
		var key string
		var good bool
		if err := rows.Scan(&key, &good); err != nil {
			return err
		}
		count++
		editable = editable && strings.HasPrefix(key, businessNotificationPrefix)
		wellFormed = wellFormed && good
	}
	if err := rows.Err(); err != nil {
		return err
	}
	switch {
	case count != expected:
		return ErrNotFound
	case !editable:
		return ErrForbidden
	case !wellFormed:
		return ErrConflict
	default:
		return nil
	}
}
