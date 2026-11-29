package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
)

const (
	maxOnlineNotificationSubscriptions  = 3
	maxPendingOnlineNotificationBatches = 8
	maxOnlineBroadcastSubscriptions     = 4096
	onlineNotificationLease             = 30 * time.Second
)

type OnlineNotification struct {
	Kind      string          `json:"kind"`
	Data      json.RawMessage `json:"data"`
	CreatedAt time.Time       `json:"created_at"`
}

type onlineNotificationMessage struct {
	Kind string          `json:"kind"`
	Data json.RawMessage `json:"data"`
}

type onlineNotificationGroup struct {
	AccountID string                      `json:"account_id"`
	Messages  []onlineNotificationMessage `json:"messages"`
}

const activeOnlineNotificationSubscription = `
	JOIN auth_sessions auth ON auth.id = sub.session_id AND auth.account_id = sub.account_id
		AND auth.access_hash = sub.access_hash AND auth.scope = 'game' AND auth.revoked_at IS NULL
		AND auth.access_expires > statement_timestamp()
	JOIN accounts account ON account.id = sub.account_id AND account.deletion_requested_at IS NULL
		AND (account.banned_until IS NULL OR account.banned_until <= statement_timestamp())
	WHERE sub.expires_at > statement_timestamp()`

func onlineInboxTopic(account string) string { return "online-inbox:" + account }

// SendOnlineNotifications queues a best-effort batch for currently subscribed
// connections. Offline recipients simply receive nothing. A later subscription
// does not consume an earlier connection's delivery. The result counts the
// current feeds that were queued, before socket writes have taken place.
func (s *Store) SendOnlineNotifications(ctx context.Context, notifications []inbox.Delivery) (int, error) {
	batch, err := inbox.PrepareBatch(notifications)
	if err != nil {
		return 0, onlineNotificationInputError(err)
	}
	groups := make([]onlineNotificationGroup, 0, len(batch.Accounts))
	for _, item := range batch.Items {
		message, err := encodeOnlineNotification(item.Kind, item.Data)
		if err != nil {
			return 0, err
		}
		if len(groups) == 0 || groups[len(groups)-1].AccountID != item.AccountID {
			groups = append(groups, onlineNotificationGroup{AccountID: item.AccountID})
		}
		group := &groups[len(groups)-1]
		group.Messages = append(group.Messages, message)
	}
	data, err := json.Marshal(groups)
	if err != nil {
		return 0, err
	}
	return InTx(ctx, s, func(tx *sql.Tx) (int, error) {
		if err := lockAccounts(ctx, tx, batch.Accounts...); err != nil {
			return 0, err
		}
		return enqueueOnlineNotifications(ctx, tx, data, nil, nil)
	})
}

// BroadcastOnlineNotification snapshots the current subscriptions and sends
// one message. A batch larger than the broadcast limit is rejected before
// delivery. Connections accepted after the snapshot cannot receive the message.
func (s *Store) BroadcastOnlineNotification(ctx context.Context, kind string, data json.RawMessage) (int, error) {
	payload, err := prepareSingleOnlineNotification(kind, data)
	if err != nil {
		return 0, err
	}
	return InTx(ctx, s, func(tx *sql.Tx) (int, error) {
		ids, accounts, err := onlineNotificationAudience(ctx, tx, nil)
		if err != nil || len(ids) == 0 {
			return 0, err
		}
		if err := lockOnlineBroadcastAccounts(ctx, tx, accounts); err != nil {
			return 0, err
		}
		return enqueueOnlineNotifications(ctx, tx, nil, ids, payload)
	})
}

func prepareSingleOnlineNotification(kind string, data json.RawMessage) ([]byte, error) {
	if !ValidKey(kind, 32) {
		return nil, ErrInvalid
	}
	data, err := inbox.NormalizeData(data)
	if err != nil {
		return nil, onlineNotificationInputError(err)
	}
	message, err := encodeOnlineNotification(kind, data)
	if err != nil {
		return nil, err
	}
	return json.Marshal([]onlineNotificationMessage{message})
}

func lockOnlineBroadcastAccounts(ctx context.Context, tx *sql.Tx, accounts []string) error {
	// Accounts deleted since the snapshot will be filtered out on delivery.
	_, err := tx.ExecContext(ctx, `SELECT id FROM accounts WHERE id = ANY($1)
		AND deletion_requested_at IS NULL ORDER BY id FOR NO KEY UPDATE`, accounts)
	return err
}

func onlineNotificationAudience(ctx context.Context, tx *sql.Tx, selected []string) ([]string, []string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT sub.id, sub.account_id FROM online_notification_subscriptions sub`+
		activeOnlineNotificationSubscription+` AND ($2::text[] IS NULL OR sub.account_id = ANY($2))
		ORDER BY sub.account_id, sub.id LIMIT $1`, maxOnlineBroadcastSubscriptions+1, selected)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var ids, accounts []string
	for rows.Next() {
		if len(ids) == maxOnlineBroadcastSubscriptions {
			return nil, nil, errRateLimited
		}
		var id, account string
		if err := rows.Scan(&id, &account); err != nil {
			return nil, nil, err
		}
		ids, accounts = append(ids, id), append(accounts, account)
	}
	return ids, slices.Compact(accounts), rows.Err()
}

func encodeOnlineNotification(kind string, data json.RawMessage) (onlineNotificationMessage, error) {
	payload, err := json.Marshal(struct {
		FormatVersion uint32          `json:"format_version"`
		Data          json.RawMessage `json:"data"`
	}{1, data})
	return onlineNotificationMessage{kind, payload}, err
}

// The caller serializes publishers with recipient account locks. Captured
// subscription rows are locked before their queues so cleanup and cascading
// deletes use the same ordering.
func enqueueOnlineNotifications(ctx context.Context, tx *sql.Tx, groups []byte, ids []string, broadcast []byte) (int, error) {
	var queued int
	err := tx.QueryRowContext(ctx, `WITH targets AS (
		SELECT sub.id::text, input.messages
		FROM jsonb_to_recordset($1::jsonb) AS input(account_id TEXT, messages JSONB)
		JOIN online_notification_subscriptions sub USING (account_id)
		UNION ALL SELECT id, $4::jsonb FROM unnest($3::text[]) AS selected(id)
	), audience AS MATERIALIZED (
		SELECT sub.id, sub.account_id, targets.messages FROM targets JOIN online_notification_subscriptions sub USING (id)`+
		activeOnlineNotificationSubscription+` ORDER BY sub.id FOR KEY SHARE OF sub
	), discarded AS (
		DELETE FROM online_notification_deliveries d WHERE d.id IN (
			SELECT older.id FROM audience a CROSS JOIN LATERAL (
				SELECT id FROM online_notification_deliveries WHERE subscription_id = a.id ORDER BY id DESC OFFSET $5
			) older
		)
	), queued AS (
		INSERT INTO online_notification_deliveries (subscription_id, messages)
		SELECT id, messages FROM audience ORDER BY id RETURNING subscription_id
	), marked AS (
		INSERT INTO live_topics (topic)
		SELECT $2 || a.account_id FROM audience a JOIN queued q ON a.id = q.subscription_id
		GROUP BY a.account_id ORDER BY a.account_id
		ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1
	) SELECT count(*) FROM queued`, groups, onlineInboxTopic(""), ids, broadcast, maxPendingOnlineNotificationBatches-1).Scan(&queued)
	return queued, onlineNotificationInputError(inbox.PayloadWriteError(err))
}

func onlineNotificationInputError(err error) error {
	if errors.Is(err, inbox.ErrInvalid) {
		return ErrInvalid
	}
	return err
}

func (s *Store) subscribeOnlineNotifications(ctx context.Context, user Identity, access [32]byte) (string, error) {
	return InTx(ctx, s, func(tx *sql.Tx) (string, error) {
		if err := lockAccounts(ctx, tx, user.ID); err != nil {
			return "", err
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM online_notification_subscriptions sub`+
			activeOnlineNotificationSubscription+` AND sub.account_id = $1`, user.ID).Scan(&count); err != nil {
			return "", err
		}
		if count >= maxOnlineNotificationSubscriptions {
			return "", errRateLimited
		}
		id := rand.Text()
		err := tx.QueryRowContext(ctx, `INSERT INTO online_notification_subscriptions (id, account_id, session_id, access_hash, expires_at)
			SELECT $1, s.account_id, s.id, s.access_hash, statement_timestamp() + $5 * INTERVAL '1 second'
			FROM auth_sessions s JOIN accounts a ON a.id = s.account_id WHERE s.id = $2 AND s.account_id = $3 AND s.access_hash = $4
			AND s.scope = 'game' AND s.revoked_at IS NULL AND s.access_expires > statement_timestamp() AND a.deletion_requested_at IS NULL
			AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp()) RETURNING id`,
			id, user.SessionID, user.ID, access[:], int(onlineNotificationLease/time.Second)).Scan(&id)
		if IsMissing(err) {
			return "", ErrUnauthorized
		}
		return id, err
	})
}

func (s *Store) renewOnlineNotifications(ctx context.Context, id string) error {
	var renewed string
	err := s.db.QueryRowContext(ctx, `UPDATE online_notification_subscriptions SET expires_at = statement_timestamp() + $2 * INTERVAL '1 second'
		WHERE id = $1 AND EXISTS (SELECT 1 FROM online_notification_subscriptions sub`+
		activeOnlineNotificationSubscription+` AND sub.id = $1) RETURNING id`, id, int(onlineNotificationLease/time.Second)).Scan(&renewed)
	if IsMissing(err) {
		return ErrUnauthorized
	}
	return err
}

func (s *Store) closeOnlineNotifications(ctx context.Context, id string) {
	_, _ = s.db.ExecContext(ctx, `DELETE FROM online_notification_subscriptions WHERE id = $1`, id)
}

func (s *Store) takeOnlineNotifications(ctx context.Context, id string) ([]OnlineNotification, error) {
	rows, err := s.db.QueryContext(ctx, `WITH delivered AS (
		DELETE FROM online_notification_deliveries d WHERE d.subscription_id = $1 AND EXISTS (
			SELECT 1 FROM online_notification_subscriptions sub`+activeOnlineNotificationSubscription+` AND sub.id = $1
		) RETURNING d.id, d.messages, d.created_at, d.expires_at
	) SELECT messages, created_at FROM delivered WHERE expires_at > statement_timestamp() ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	notifications := []OnlineNotification{}
	for rows.Next() {
		var raw []byte
		var createdAt time.Time
		if err := rows.Scan(&raw, &createdAt); err != nil {
			return nil, err
		}
		var messages []onlineNotificationMessage
		if err := json.Unmarshal(raw, &messages); err != nil {
			return nil, err
		}
		for _, message := range messages {
			notifications = append(notifications, OnlineNotification{message.Kind, message.Data, createdAt})
		}
	}
	return notifications, rows.Err()
}

func (s *Store) pruneOnlineNotifications(ctx context.Context) error {
	_, subscriptions := s.db.ExecContext(ctx, `DELETE FROM online_notification_subscriptions WHERE id IN (
		SELECT id FROM online_notification_subscriptions WHERE expires_at <= statement_timestamp()
		ORDER BY expires_at LIMIT 1024 FOR UPDATE SKIP LOCKED)`)
	_, deliveries := s.db.ExecContext(ctx, `DELETE FROM online_notification_deliveries WHERE id IN (
		SELECT id FROM online_notification_deliveries WHERE expires_at <= statement_timestamp()
		ORDER BY expires_at LIMIT 4096 FOR UPDATE SKIP LOCKED)`)
	return errors.Join(subscriptions, deliveries)
}
