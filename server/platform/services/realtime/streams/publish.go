// Package streams orders and publishes realtime stream messages.
package streams

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/topics"
)

var (
	ErrInvalid     = errors.New("invalid request")
	ErrNotFound    = errors.New("record not found")
	ErrRateLimited = errors.New("request limit reached")
)

const (
	MemberLimit      = 64
	payloadLimit     = 4096
	retainedMessages = 64
	reliableTTL      = 30 * time.Second
	latestTTL        = 5 * time.Second
)

// Stream identifies one incarnation of a game-owned, temporary stream.
// Clients receive its ID through the game feature that opened it.
type Stream struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Key       string    `json:"key"`
	ExpiresAt time.Time `json:"expires_at"`
}

type Delivery string

const (
	Reliable Delivery = "reliable"
	Latest   Delivery = "latest"
)

type Head struct {
	Stream
	Reliable, Latest int64
}

// All reads of a presence use the current game login and access token. A
// refreshed credential may take over its own leased presence on reconnect.
const LiveMembersSQL = ` FROM realtime_stream_members p
	JOIN auth_sessions auth ON auth.id = p.session_id AND auth.scope = 'game'
	AND auth.revoked_at IS NULL AND auth.access_hash = p.access_hash AND auth.access_expires > statement_timestamp()
	JOIN accounts a ON a.id = auth.account_id AND a.deletion_requested_at IS NULL
	AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())
	JOIN realtime_stream_accounts allowed ON allowed.stream_id = p.stream_id AND allowed.account_id = a.id
	WHERE p.stream_id = $1 AND p.expires_at > statement_timestamp()`

func Topic(id string) string { return "stream:" + id }

func ValidID(id string) bool { return len(id) == 26 && keys.Valid(id, 26) }

func lockStream(ctx context.Context, tx *sql.Tx, id string) (Head, error) {
	return ReadHead(tx.QueryRowContext(ctx, `SELECT id, kind, stream_key, expires_at, reliable_sequence, latest_sequence
		FROM realtime_streams WHERE id = $1 AND expires_at > statement_timestamp() FOR UPDATE`, id))
}

func ReadHead(row *sql.Row) (Head, error) {
	var head Head
	err := row.Scan(&head.ID, &head.Kind, &head.Key, &head.ExpiresAt, &head.Reliable, &head.Latest)
	if errors.Is(err, sql.ErrNoRows) {
		return Head{}, ErrNotFound
	}
	return head, err
}

// Publish locks the stream before selecting recipients and assigning an
// ordered sequence. Insert and revision advance commit together. Nil
// recipients broadcast, and an explicit empty list has no audience.
func Publish(ctx context.Context, db *sql.DB, stream, kind string, data []byte, binary bool,
	delivery Delivery, recipients []string) error {
	if !ValidID(stream) || !keys.Valid(kind, 32) || len(data) > payloadLimit || !binary && !utf8.Valid(data) || len(recipients) > MemberLimit ||
		delivery != Reliable && delivery != Latest {
		return ErrInvalid
	}
	for _, recipient := range recipients {
		if !ValidID(recipient) {
			return ErrInvalid
		}
	}
	if recipients != nil && len(recipients) == 0 {
		return nil
	}
	wanted := slices.Clone(recipients)
	slices.Sort(wanted)
	wanted = slices.Compact(wanted)
	if data == nil {
		data = []byte{}
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := publishTx(ctx, tx, stream, kind, data, binary, delivery, wanted); err != nil {
		return err
	}
	return tx.Commit()
}

func publishTx(ctx context.Context, tx *sql.Tx, stream, kind string, data []byte, binary bool, delivery Delivery, wanted []string) error {
	if _, err := lockStream(ctx, tx, stream); err != nil {
		return err
	}
	var audience []string
	err := tx.QueryRowContext(ctx, `SELECT ARRAY(SELECT p.presence_id::text`+LiveMembersSQL+`
		AND ($2::text[] IS NULL OR p.presence_id::text = ANY($2)) ORDER BY p.presence_id)`, stream, wanted).Scan(&audience)
	if err != nil {
		return err
	}
	if wanted != nil && !slices.Equal(wanted, audience) {
		return identity.ErrForbidden
	}
	if len(audience) == 0 {
		return nil
	}
	reliable := delivery == Reliable
	var sequence int64
	err = tx.QueryRowContext(ctx, `WITH clock AS (SELECT extract(epoch FROM date_trunc('second', statement_timestamp()))::bigint AS second)
		UPDATE realtime_streams s SET reliable_sequence = reliable_sequence + $2::boolean::integer,
		latest_sequence = latest_sequence + (NOT $2::boolean)::integer,
		publish_second = clock.second, published_in_second = CASE WHEN publish_second = clock.second THEN published_in_second + 1 ELSE 1 END
		FROM clock WHERE s.id = $1 AND (publish_second <> clock.second OR published_in_second < 16)
		RETURNING CASE WHEN $2 THEN reliable_sequence ELSE latest_sequence END`, stream, reliable).Scan(&sequence)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrRateLimited
	}
	if err != nil {
		return err
	}
	ttl := reliableTTL
	if !reliable {
		ttl = latestTTL
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM realtime_stream_messages
		WHERE stream_id = $1 AND reliable = $2 AND (sequence <= $3 OR expires_at <= statement_timestamp() OR
		(NOT $2 AND kind = $4 AND recipients = $5::varchar(26)[]))`, stream, reliable, sequence-retainedMessages, kind, audience); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO realtime_stream_messages
		(stream_id, reliable, sequence, kind, is_binary, payload, recipients, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7::varchar(26)[], statement_timestamp() + $8 * INTERVAL '1 second')`,
		stream, reliable, sequence, kind, binary, data, audience, int64(ttl.Seconds())); err != nil {
		return err
	}
	return topics.Advance(ctx, tx, Topic(stream))
}

func PruneMessages(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, `DELETE FROM realtime_stream_messages WHERE (stream_id, reliable, sequence) IN (
		SELECT stream_id, reliable, sequence FROM realtime_stream_messages WHERE expires_at <= statement_timestamp()
		ORDER BY expires_at LIMIT 4096 FOR UPDATE SKIP LOCKED)`)
	return err
}
