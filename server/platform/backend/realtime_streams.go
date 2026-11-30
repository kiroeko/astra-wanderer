package backend

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/streams"
)

const streamRenew = streams.RenewEvery
const streamLease = streams.LeaseDuration

type RealtimeStream = streams.Stream
type RealtimeStreamOptions = streams.OpenOptions

type RealtimeStreamMember struct {
	ID          string `json:"id"`
	AccountID   string `json:"account_id"`
	DisplayName string `json:"display_name"`
	Status      string `json:"status"`
	Hidden      bool   `json:"hidden"`
}

type RealtimeStreamStatus = streams.MemberStatus

type StreamDelivery = streams.Delivery

const (
	StreamReliable = streams.Reliable
	StreamLatest   = streams.Latest
)

type RealtimeStreamMessage struct {
	Kind     string         `json:"kind"`
	Delivery StreamDelivery `json:"delivery"`
	Sequence int64          `json:"sequence"`
	Text     *string        `json:"text,omitempty"`
	Data     *[]byte        `json:"data,omitempty"`
}

type streamHead = streams.Head

const liveStreamMembers = streams.LiveMembersSQL

func streamTopic(id string) string { return streams.Topic(id) }

func validStreamID(id string) bool { return streams.ValidID(id) }

func validStreamStatus(status RealtimeStreamStatus) bool { return streams.ValidStatus(status) }

func (s *Store) OpenRealtimeStream(ctx context.Context, kind, key string, options RealtimeStreamOptions) (RealtimeStream, error) {
	stream, err := streams.Open(ctx, s.db, kind, key, options)
	return stream, streamError(err)
}

func readStreamHead(row *sql.Row) (streamHead, error) {
	head, err := streams.ReadHead(row)
	return head, streamError(err)
}

// RealtimeStreamMembers lists present game sessions. includeHidden is only
// available to trusted callers; the game subscriber always sees the public list.
func (s *Store) RealtimeStreamMembers(ctx context.Context, id string, includeHidden bool) ([]RealtimeStreamMember, error) {
	if !validStreamID(id) {
		return nil, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := readStreamHead(tx.QueryRowContext(ctx, `SELECT id, kind, stream_key, expires_at, reliable_sequence, latest_sequence
		FROM realtime_streams WHERE id = $1 AND expires_at > statement_timestamp()`, id)); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT p.presence_id, a.id, a.display_name, p.status, p.hidden`+liveStreamMembers+
		` AND ($2 OR NOT p.hidden) ORDER BY p.presence_id`, id, includeHidden)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	members := []RealtimeStreamMember{}
	for rows.Next() {
		var member RealtimeStreamMember
		if err := rows.Scan(&member.ID, &member.AccountID, &member.DisplayName, &member.Status, &member.Hidden); err != nil {
			return nil, err
		}
		members = append(members, member)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return members, tx.Commit()
}

func (s *Store) RealtimeStreamMember(ctx context.Context, stream, presence string) (RealtimeStreamMember, error) {
	if !validStreamID(stream) || !validStreamID(presence) {
		return RealtimeStreamMember{}, ErrInvalid
	}
	var member RealtimeStreamMember
	err := s.db.QueryRowContext(ctx, `SELECT p.presence_id, a.id, a.display_name, p.status, p.hidden`+liveStreamMembers+`
		AND p.presence_id = $2 AND EXISTS (SELECT 1 FROM realtime_streams WHERE id = $1 AND expires_at > statement_timestamp())`,
		stream, presence).Scan(&member.ID, &member.AccountID, &member.DisplayName, &member.Status, &member.Hidden)
	if IsMissing(err) {
		return RealtimeStreamMember{}, ErrNotFound
	}
	return member, err
}

func (s *Store) RealtimeStreamCount(ctx context.Context, stream string, includeHidden bool) (int, error) {
	if !validStreamID(stream) {
		return 0, ErrInvalid
	}
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT (SELECT count(*)`+liveStreamMembers+` AND ($2 OR NOT p.hidden))
		FROM realtime_streams WHERE id = $1 AND expires_at > statement_timestamp()`, stream, includeHidden).Scan(&count)
	if IsMissing(err) {
		return 0, ErrNotFound
	}
	return count, err
}

func (s *Store) KickRealtimeStreamMember(ctx context.Context, stream, presence string) error {
	return streamError(streams.Kick(ctx, s.db, stream, presence))
}

func (s *Store) CloseRealtimeStream(ctx context.Context, stream string) error {
	return streamError(streams.Close(ctx, s.db, stream))
}
