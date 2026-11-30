package backend

import (
	"context"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/streams"
)

// SendRealtimeStreamText publishes bounded UTF-8 under a game-defined kind.
// A nil recipient slice broadcasts; an explicitly empty slice sends nothing.
func (s *Store) SendRealtimeStreamText(ctx context.Context, stream, kind, text string, delivery StreamDelivery, recipients []string) error {
	return streamError(streams.Publish(ctx, s.db, stream, kind, []byte(text), false, delivery, recipients))
}

// SendRealtimeStreamBytes publishes an opaque, game-defined payload within
// this stream. A recipient from another stream rejects the whole request.
func (s *Store) SendRealtimeStreamBytes(ctx context.Context, stream, kind string, data []byte, delivery StreamDelivery, recipients []string) error {
	return streamError(streams.Publish(ctx, s.db, stream, kind, data, true, delivery, recipients))
}

func streamError(err error) error {
	switch err {
	case streams.ErrInvalid:
		return ErrInvalid
	case streams.ErrNotFound:
		return ErrNotFound
	case streams.ErrRateLimited:
		return errRateLimited
	default:
		return err
	}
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
	key := session.Lease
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
	WHERE s.id = $1 AND s.expires_at > statement_timestamp()`, key.Stream, key.Session, key.Connection, session.After, session.Latest).
		Scan(&view.ID, &view.Kind, &view.Key, &view.ExpiresAt, &view.Reliable, &view.Latest,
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
