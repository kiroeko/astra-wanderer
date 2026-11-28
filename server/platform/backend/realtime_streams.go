package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	streamMemberLimit  = 64
	streamPayloadLimit = 4096
	streamRetained     = 64
	streamRenew        = 8 * time.Second
	streamLease        = 3 * streamRenew
	streamReliableTTL  = 30 * time.Second
	streamLatestTTL    = 5 * time.Second
)

// RealtimeStream identifies one incarnation of a game-owned, temporary stream.
// Clients receive its ID through the game feature that opened it.
type RealtimeStream struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Key       string    `json:"key"`
	ExpiresAt time.Time `json:"expires_at"`
}

type RealtimeStreamOptions struct {
	Accounts []string
	Lifetime time.Duration
}

type RealtimeStreamMember struct {
	ID          string `json:"id"`
	AccountID   string `json:"account_id"`
	DisplayName string `json:"display_name"`
	Status      string `json:"status"`
	Hidden      bool   `json:"hidden"`
}

type RealtimeStreamStatus struct {
	Status string `json:"status"`
	Hidden bool   `json:"hidden"`
}

type StreamDelivery string

const (
	StreamReliable StreamDelivery = "reliable"
	StreamLatest   StreamDelivery = "latest"
)

type RealtimeStreamMessage struct {
	Kind     string         `json:"kind"`
	Delivery StreamDelivery `json:"delivery"`
	Sequence int64          `json:"sequence"`
	Text     *string        `json:"text,omitempty"`
	Data     *[]byte        `json:"data,omitempty"`
}

type streamHead struct {
	RealtimeStream
	reliable, latest int64
}

type streamLeaseKey struct {
	stream, session, connection string
}

// All reads of a presence use the current game login and access token. A
// refreshed credential may take over its own leased presence on reconnect.
const liveStreamMembers = ` FROM realtime_stream_members p
	JOIN auth_sessions auth ON auth.id = p.session_id AND auth.scope = 'game'
	AND auth.revoked_at IS NULL AND auth.access_hash = p.access_hash AND auth.access_expires > statement_timestamp()
	JOIN accounts a ON a.id = auth.account_id AND a.deletion_requested_at IS NULL
	AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())
	JOIN realtime_stream_accounts allowed ON allowed.stream_id = p.stream_id AND allowed.account_id = a.id
	WHERE p.stream_id = $1 AND p.expires_at > statement_timestamp()`

func streamTopic(id string) string { return "stream:" + id }

func validStreamID(id string) bool { return len(id) == 26 && ValidKey(id, 26) }

func validStreamStatus(status RealtimeStreamStatus) bool {
	return len(status.Status) <= 256 && utf8.ValidString(status.Status) && !strings.ContainsRune(status.Status, 0)
}

// OpenRealtimeStream opens a bounded private stream for accounts authorized
// by the calling game feature. Both its key and audience are server-owned.
func (s *Store) OpenRealtimeStream(ctx context.Context, kind, key string, options RealtimeStreamOptions) (RealtimeStream, error) {
	if !ValidKey(kind, 32) || !ValidKey(key, 64) || len(options.Accounts) == 0 || len(options.Accounts) > streamMemberLimit ||
		options.Lifetime < time.Second || options.Lifetime > 24*time.Hour || options.Lifetime%time.Second != 0 {
		return RealtimeStream{}, ErrInvalid
	}
	accounts := slices.Clone(options.Accounts)
	slices.Sort(accounts)
	accounts = slices.Compact(accounts)
	for _, account := range accounts {
		if !ValidKey(account, 64) {
			return RealtimeStream{}, ErrInvalid
		}
	}
	return InTx(ctx, s, func(tx *sql.Tx) (RealtimeStream, error) {
		if _, err := tx.ExecContext(ctx, `DELETE FROM realtime_streams WHERE kind = $1 AND stream_key = $2 AND expires_at <= statement_timestamp()`, kind, key); err != nil {
			return RealtimeStream{}, err
		}
		stream := RealtimeStream{ID: rand.Text(), Kind: kind, Key: key}
		err := tx.QueryRowContext(ctx, `INSERT INTO realtime_streams (id, kind, stream_key, expires_at)
			VALUES ($1, $2, $3, statement_timestamp() + $4 * INTERVAL '1 second') RETURNING expires_at`,
			stream.ID, kind, key, int(options.Lifetime/time.Second)).Scan(&stream.ExpiresAt)
		if err != nil {
			return RealtimeStream{}, DuplicateRecord(err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO realtime_stream_accounts (stream_id, account_id)
			SELECT $1, account FROM unnest($2::text[]) account ORDER BY account COLLATE "C"`, stream.ID, accounts); err != nil {
			if SQLState(err) == "23503" {
				return RealtimeStream{}, ErrNotFound
			}
			return RealtimeStream{}, err
		}
		return stream, nil
	})
}

func lockStream(ctx context.Context, tx *sql.Tx, id string) (streamHead, error) {
	return readStreamHead(tx.QueryRowContext(ctx, `SELECT id, kind, stream_key, expires_at, reliable_sequence, latest_sequence
		FROM realtime_streams WHERE id = $1 AND expires_at > statement_timestamp() FOR UPDATE`, id))
}

func readStreamHead(row *sql.Row) (streamHead, error) {
	var head streamHead
	err := row.Scan(&head.ID, &head.Kind, &head.Key, &head.ExpiresAt, &head.reliable, &head.latest)
	if IsMissing(err) {
		return streamHead{}, ErrNotFound
	}
	return head, err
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
	if !validStreamID(stream) || !validStreamID(presence) {
		return ErrInvalid
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if _, err := lockStream(ctx, tx, stream); err != nil {
			return struct{}{}, err
		}
		result, err := tx.ExecContext(ctx, `DELETE FROM realtime_stream_members WHERE stream_id = $1 AND presence_id = $2`, stream, presence)
		return struct{}{}, markLiveChange(ctx, tx, streamTopic(stream), result, err)
	})
	return err
}

func (s *Store) CloseRealtimeStream(ctx context.Context, stream string) error {
	if !validStreamID(stream) {
		return ErrInvalid
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		result, err := tx.ExecContext(ctx, `DELETE FROM realtime_streams WHERE id = $1`, stream)
		return struct{}{}, markLiveChange(ctx, tx, streamTopic(stream), result, err)
	})
	return err
}
