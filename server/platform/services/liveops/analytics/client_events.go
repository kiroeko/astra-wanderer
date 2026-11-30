package analytics

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

const (
	MaxClientEvents = 32
	SourceClient    = "client"
	SourceServer    = "server"
)

// ClientEvent describes one locally buffered observation. The transport
// supplies the authenticated account separately from this payload.
type ClientEvent struct {
	ID         string          `json:"id"`
	Kind       string          `json:"kind"`
	Mode       string          `json:"mode,omitempty"`
	Room       string          `json:"room,omitempty"`
	OccurredAt time.Time       `json:"occurred_at"`
	Properties json.RawMessage `json:"properties,omitempty"`
}

// IngestClientEvents atomically acknowledges one batch for the authenticated
// account. Retries with the same IDs and equal content are successful. A
// changed duplicate rolls back the whole batch.
func IngestClientEvents(ctx context.Context, db *sql.DB, account string, events []ClientEvent) error {
	if len(events) == 0 || len(events) > MaxClientEvents || !keys.Valid(account, 64) {
		return postgres.ErrInvalid
	}
	normalized := make([]ClientEvent, len(events))
	identities := make(map[string]struct{}, len(events))
	for i, event := range events {
		if !keys.Valid(event.ID, 96) || !keys.Valid(event.Kind, 64) || event.OccurredAt.IsZero() ||
			(event.Mode != "" && !keys.Valid(event.Mode, 64)) || (event.Room != "" && !keys.Valid(event.Room, 64)) {
			return postgres.ErrInvalid
		}
		properties, err := NormalizeProperties(event.Properties)
		if err != nil {
			return err
		}
		// The same locally generated ID can occur under another account.
		// A digest also keeps raw client IDs out of operator responses.
		digest := sha256.Sum256([]byte(account + "\x00" + event.ID))
		event.ID = hex.EncodeToString(digest[:])
		event.OccurredAt = event.OccurredAt.UTC().Truncate(time.Microsecond)
		event.Properties = properties
		normalized[i] = event
		identities[event.ID] = struct{}{}
	}
	payload, err := json.Marshal(normalized)
	if err != nil {
		return postgres.ErrInvalid
	}
	_, err = postgres.InTx(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, insertClientEvents(ctx, tx, account, payload, len(identities))
	})
	return err
}

func insertClientEvents(ctx context.Context, tx *sql.Tx, account string, payload []byte, count int) error {
	// DISTINCT collapses byte-different JSONB representations of the same
	// event. If a local ID has two distinct values, the source is empty.
	// Sort keys so concurrent overlapping batches acquire locks in order.
	const query = `WITH events AS MATERIALIZED (
		SELECT DISTINCT id COLLATE "C", kind COLLATE "C", mode COLLATE "C", room COLLATE "C", occurred_at, properties
		FROM jsonb_to_recordset($2::jsonb) AS e(id text, kind text, mode text, room text, occurred_at timestamptz, properties jsonb)
	)
	INSERT INTO analytics_events AS stored (source, event_key, kind, mode_key, room_id, account_id, occurred_at, properties)
	SELECT 'client', id, kind, mode, room, $1, occurred_at, properties
	FROM events WHERE (SELECT count(*) FROM events) = $3
	ORDER BY id
	ON CONFLICT (event_key) WHERE source = 'client' DO UPDATE SET event_key = EXCLUDED.event_key
	WHERE (stored.kind, stored.mode_key, stored.room_id, stored.account_id, stored.occurred_at, stored.properties)
		IS NOT DISTINCT FROM (EXCLUDED.kind, EXCLUDED.mode_key, EXCLUDED.room_id, EXCLUDED.account_id, EXCLUDED.occurred_at, EXCLUDED.properties)`
	result, err := tx.ExecContext(ctx, query, account, string(payload), count)
	if err != nil {
		switch postgres.SQLState(err) {
		case "23503":
			return postgres.ErrNotFound
		case "22P02", "22P05", "22003", "22007", "22008", "23514":
			return postgres.ErrInvalid
		}
		return err
	}
	writes, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if writes != int64(count) {
		return postgres.ErrConflict
	}
	return nil
}
