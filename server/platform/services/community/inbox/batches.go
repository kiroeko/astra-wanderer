package inbox

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"slices"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

const (
	businessNotificationPrefix   = "business:"
	maxBusinessNotificationBatch = 64
	maxBusinessNotificationData  = 4 << 10
	maxBusinessNotificationBytes = 64 << 10
)

// Delivery is a trusted game notification. Key distinguishes
// entries for the same recipient in a single batch. Data is one JSON object.
type Delivery struct {
	AccountID string          `json:"account_id"`
	Key       string          `json:"key"`
	Kind      string          `json:"kind"`
	Data      json.RawMessage `json:"data"`
}

type Batch struct {
	Items    []Delivery
	Accounts []string
}

// PrepareBatch validates, normalizes and orders targeted notices.
func PrepareBatch(inputs []Delivery) (Batch, error) {
	if len(inputs) == 0 || len(inputs) > maxBusinessNotificationBatch {
		return Batch{}, ErrInvalid
	}
	items := slices.Clone(inputs)
	var bytesUsed int
	for i := range items {
		item := &items[i]
		if !keys.Valid(item.AccountID, 64) || !keys.Valid(item.Key, 64) || !keys.Valid(item.Kind, 32) {
			return Batch{}, ErrInvalid
		}
		data, err := NormalizeData(item.Data)
		if err != nil {
			return Batch{}, err
		}
		item.Data = data
		bytesUsed += len(item.AccountID) + len(item.Key) + len(item.Kind) + len(data)
		if bytesUsed > maxBusinessNotificationBytes {
			return Batch{}, ErrInvalid
		}
	}
	slices.SortFunc(items, func(a, b Delivery) int {
		return cmp.Or(cmp.Compare(a.AccountID, b.AccountID), cmp.Compare(a.Key, b.Key))
	})
	accounts := make([]string, 0, len(items))
	for i, item := range items {
		if i == 0 || items[i-1].AccountID != item.AccountID {
			accounts = append(accounts, item.AccountID)
		} else if items[i-1].Key == item.Key {
			return Batch{}, ErrInvalid
		}
	}
	return Batch{items, accounts}, nil
}

// NormalizeData checks the object and preserves exact numeric literals.
func NormalizeData(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) > maxBusinessNotificationData || !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, ErrInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil || object == nil {
		return nil, ErrInvalid
	}
	data, err := json.Marshal(object)
	if err != nil || len(data) > maxBusinessNotificationData {
		return nil, ErrInvalid
	}
	return data, nil
}

type storedNotificationInput struct {
	AccountID string          `json:"account_id"`
	EventKey  string          `json:"event_key"`
	Kind      string          `json:"kind"`
	Data      json.RawMessage `json:"data"`
}

// SendBatch writes the full batch to the recipient inboxes in one
// transaction. Source isolates callers' request keys. Retrying the same request
// returns its original count without recreating read or deleted notifications.
func (s Repository) SendBatch(ctx context.Context, source, requestKey string, notifications []Delivery) (int, error) {
	if !keys.Valid(source, 32) || !keys.Valid(requestKey, 64) {
		return 0, ErrInvalid
	}
	batch, err := PrepareBatch(notifications)
	if err != nil {
		return 0, err
	}
	entries := make([]storedNotificationInput, 0, len(batch.Items))
	for _, item := range batch.Items {
		entries = append(entries, storedNotificationInput{item.AccountID, businessNotificationPrefix + source + ":" + requestKey + ":" + item.Key, item.Kind, item.Data})
	}
	data, err := json.Marshal(entries)
	if err != nil {
		return 0, err
	}
	fingerprint := sha256.Sum256(data)
	return inTx(ctx, s, func(tx *sql.Tx) (int, error) {
		assigned, err := tx.ExecContext(ctx, `INSERT INTO business_notification_batches (source, request_key, payload_hash)
			VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, source, requestKey, fingerprint[:])
		if err != nil {
			return 0, err
		}
		added, err := assigned.RowsAffected()
		if err != nil {
			return 0, err
		}
		if added == 0 {
			var previous []byte
			if err := tx.QueryRowContext(ctx, `SELECT payload_hash FROM business_notification_batches WHERE source = $1 AND request_key = $2`,
				source, requestKey).Scan(&previous); err != nil {
				return 0, err
			}
			if !bytes.Equal(previous, fingerprint[:]) {
				return 0, ErrConflict
			}
			return len(batch.Items), nil
		}
		if err := lockAccounts(ctx, tx, batch.Accounts...); err != nil {
			return 0, err
		}
		_, err = tx.ExecContext(ctx, `WITH written AS (
			INSERT INTO notifications (account_id, event_key, kind, body)
			SELECT account_id, event_key, kind, jsonb_build_object('format_version', 1, 'data', data)
			FROM jsonb_to_recordset($1::jsonb) AS input(account_id TEXT, event_key TEXT, kind TEXT, data JSONB)
			ORDER BY account_id COLLATE "C", event_key COLLATE "C"
			RETURNING account_id
		)
		INSERT INTO live_topics (topic)
		SELECT $2 || account_id FROM written GROUP BY account_id ORDER BY account_id
		ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1`, data, Topic(""))
		return len(batch.Items), PayloadWriteError(err)
	})
}

func PayloadWriteError(err error) error {
	switch sqlState(err) {
	case "22P05", "22003":
		return ErrInvalid
	default:
		return err
	}
}
