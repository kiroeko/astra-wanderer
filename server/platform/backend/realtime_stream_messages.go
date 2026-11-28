package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"unicode/utf8"
)

// SendRealtimeStreamText publishes bounded UTF-8 under a game-defined kind.
// A nil recipient slice broadcasts; an explicitly empty slice sends nothing.
func (s *Store) SendRealtimeStreamText(ctx context.Context, stream, kind, text string, delivery StreamDelivery, recipients []string) error {
	if len(text) > streamPayloadLimit || !utf8.ValidString(text) {
		return ErrInvalid
	}
	return s.sendRealtimeStreamMessage(ctx, stream, kind, []byte(text), false, delivery, recipients)
}

// SendRealtimeStreamBytes publishes an opaque, game-defined payload within
// this stream. A recipient from another stream rejects the whole request.
func (s *Store) SendRealtimeStreamBytes(ctx context.Context, stream, kind string, data []byte, delivery StreamDelivery, recipients []string) error {
	return s.sendRealtimeStreamMessage(ctx, stream, kind, data, true, delivery, recipients)
}

func (s *Store) sendRealtimeStreamMessage(ctx context.Context, stream, kind string, data []byte, binary bool,
	delivery StreamDelivery, recipients []string) error {
	if !validStreamID(stream) || !ValidKey(kind, 32) || len(data) > streamPayloadLimit || len(recipients) > streamMemberLimit ||
		delivery != StreamReliable && delivery != StreamLatest {
		return ErrInvalid
	}
	for _, recipient := range recipients {
		if !validStreamID(recipient) {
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
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if _, err := lockStream(ctx, tx, stream); err != nil {
			return struct{}{}, err
		}
		var audience []string
		err := tx.QueryRowContext(ctx, `SELECT ARRAY(SELECT p.presence_id::text`+liveStreamMembers+`
			AND ($2::text[] IS NULL OR p.presence_id::text = ANY($2)) ORDER BY p.presence_id)`, stream, wanted).Scan(&audience)
		if err != nil {
			return struct{}{}, err
		}
		if wanted != nil && !slices.Equal(wanted, audience) {
			return struct{}{}, ErrForbidden
		}
		if len(audience) == 0 {
			return struct{}{}, nil
		}
		reliable := delivery == StreamReliable
		var sequence int64
		err = tx.QueryRowContext(ctx, `WITH clock AS (SELECT extract(epoch FROM date_trunc('second', statement_timestamp()))::bigint AS second)
			UPDATE realtime_streams s SET reliable_sequence = reliable_sequence + $2::boolean::integer,
			latest_sequence = latest_sequence + (NOT $2::boolean)::integer,
			publish_second = clock.second, published_in_second = CASE WHEN publish_second = clock.second THEN published_in_second + 1 ELSE 1 END
			FROM clock WHERE s.id = $1 AND (publish_second <> clock.second OR published_in_second < 16)
			RETURNING CASE WHEN $2 THEN reliable_sequence ELSE latest_sequence END`, stream, reliable).Scan(&sequence)
		if IsMissing(err) {
			return struct{}{}, errRateLimited
		}
		if err != nil {
			return struct{}{}, err
		}
		ttl := streamReliableTTL
		if !reliable {
			ttl = streamLatestTTL
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM realtime_stream_messages
			WHERE stream_id = $1 AND reliable = $2 AND (sequence <= $3 OR expires_at <= statement_timestamp() OR
			(NOT $2 AND kind = $4 AND recipients = $5::varchar(26)[]))`, stream, reliable, sequence-streamRetained, kind, audience); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO realtime_stream_messages
			(stream_id, reliable, sequence, kind, is_binary, payload, recipients, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7::varchar(26)[], statement_timestamp() + $8 * INTERVAL '1 second')`,
			stream, reliable, sequence, kind, binary, data, audience, int64(ttl.Seconds())); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, markLive(ctx, tx, streamTopic(stream))
	})
	return err
}

type streamProjection struct {
	streamHead
	self         RealtimeStreamMember
	members      []RealtimeStreamMember
	minimumAfter int64
	messages     []RealtimeStreamMessage
}

type storedStreamMessage struct {
	Kind     string `json:"kind"`
	Sequence int64  `json:"sequence"`
	Reliable bool   `json:"reliable"`
	Binary   bool   `json:"binary"`
	Payload  []byte `json:"payload"`
}

func (s *Store) realtimeStreamProjection(ctx context.Context, session streamSession) (streamProjection, error) {
	key := session.lease
	var view streamProjection
	var members, messages []byte
	err := s.db.QueryRowContext(ctx, `WITH active AS MATERIALIZED (
		SELECT p.session_id, p.connection_id, p.presence_id, a.id AS account_id, a.display_name, p.status, p.hidden`+liveStreamMembers+`
	)
	SELECT s.id, s.kind, s.stream_key, s.expires_at, s.reliable_sequence, s.latest_sequence,
		own.presence_id, own.account_id, own.display_name, own.status, own.hidden,
		COALESCE((SELECT jsonb_agg(jsonb_build_object('id', presence_id, 'account_id', account_id, 'display_name', display_name,
			'status', status, 'hidden', hidden) ORDER BY presence_id) FROM active WHERE NOT hidden), '[]'::jsonb),
		COALESCE((SELECT min(sequence) - 1 FROM realtime_stream_messages WHERE stream_id = s.id AND reliable
			AND expires_at > statement_timestamp()), s.reliable_sequence),
		COALESCE((SELECT jsonb_agg(jsonb_build_object('kind', m.kind, 'sequence', m.sequence, 'reliable', m.reliable,
			'binary', m.is_binary, 'payload', replace(encode(m.payload, 'base64'), chr(10), '')) ORDER BY m.reliable DESC, m.sequence)
			FROM realtime_stream_messages m WHERE m.stream_id = s.id AND m.expires_at > statement_timestamp()
			AND own.presence_id = ANY(m.recipients) AND (m.reliable AND m.sequence > $4 OR NOT m.reliable AND m.sequence > $5)), '[]'::jsonb)
	FROM realtime_streams s JOIN active own ON own.session_id = $2 AND own.connection_id = $3
	WHERE s.id = $1 AND s.expires_at > statement_timestamp()`, key.stream, key.session, key.connection, session.after, session.latest).
		Scan(&view.ID, &view.Kind, &view.Key, &view.ExpiresAt, &view.reliable, &view.latest,
			&view.self.ID, &view.self.AccountID, &view.self.DisplayName, &view.self.Status, &view.self.Hidden,
			&members, &view.minimumAfter, &messages)
	if IsMissing(err) {
		return streamProjection{}, ErrUnauthorized
	}
	if err != nil {
		return streamProjection{}, err
	}
	if err := json.Unmarshal(members, &view.members); err != nil {
		return streamProjection{}, err
	}
	var stored []storedStreamMessage
	if err := json.Unmarshal(messages, &stored); err != nil {
		return streamProjection{}, err
	}
	view.messages = make([]RealtimeStreamMessage, 0, len(stored))
	for _, row := range stored {
		message := RealtimeStreamMessage{Kind: row.Kind, Sequence: row.Sequence, Delivery: StreamLatest}
		if row.Reliable {
			message.Delivery = StreamReliable
		}
		if row.Binary {
			message.Data = &row.Payload
		} else {
			value := string(row.Payload)
			message.Text = &value
		}
		view.messages = append(view.messages, message)
	}
	return view, nil
}
