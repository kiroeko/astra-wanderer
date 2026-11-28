package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"
)

type streamResume struct {
	presence string
	after    int64
}

type streamSession struct {
	lease    streamLeaseKey
	presence string
	after    int64
	latest   int64
	resumed  bool
}

func (s *Store) joinRealtimeStream(ctx context.Context, stream string, user Identity, access [32]byte,
	status RealtimeStreamStatus, cursor streamResume) (streamSession, error) {
	if !validStreamID(stream) || !validStreamStatus(status) {
		return streamSession{}, ErrInvalid
	}
	return InTx(ctx, s, func(tx *sql.Tx) (streamSession, error) {
		head, err := lockStream(ctx, tx, stream)
		if err != nil {
			return streamSession{}, err
		}
		var allowed bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM realtime_stream_accounts
			WHERE stream_id = $1 AND account_id = a.id) FROM auth_sessions auth JOIN accounts a ON a.id = auth.account_id
			WHERE auth.id = $2 AND a.id = $3 AND auth.access_hash = $4 AND auth.scope = 'game' AND auth.revoked_at IS NULL
			AND auth.access_expires > statement_timestamp() AND a.deletion_requested_at IS NULL
			AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())`,
			stream, user.SessionID, user.ID, access[:]).Scan(&allowed)
		if IsMissing(err) {
			return streamSession{}, ErrUnauthorized
		}
		if err != nil {
			return streamSession{}, err
		}
		if !allowed {
			return streamSession{}, ErrForbidden
		}
		result := streamSession{lease: streamLeaseKey{stream, user.SessionID, rand.Text()}, after: head.reliable, latest: head.latest}
		var alreadyActive bool
		var active int
		if err := tx.QueryRowContext(ctx, `SELECT count(*), COALESCE(bool_or(p.session_id = $2), false)`+liveStreamMembers,
			stream, user.SessionID).Scan(&active, &alreadyActive); err != nil {
			return streamSession{}, err
		}
		if !alreadyActive && active >= streamMemberLimit {
			return streamSession{}, errRateLimited
		}
		var joined int64
		err = tx.QueryRowContext(ctx, `SELECT presence_id, joined_sequence FROM realtime_stream_members
			WHERE stream_id = $1 AND session_id = $2 AND expires_at > statement_timestamp()`, stream, user.SessionID).Scan(&result.presence, &joined)
		if err != nil && !IsMissing(err) {
			return streamSession{}, err
		}
		if IsMissing(err) {
			result.presence, joined = rand.Text(), head.reliable
		}
		if cursor.presence == result.presence && cursor.after >= joined && cursor.after <= head.reliable {
			result.after, result.resumed = cursor.after, true
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO realtime_stream_members AS p
			(stream_id, session_id, presence_id, connection_id, access_hash, status, hidden, joined_sequence, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, statement_timestamp() + $9 * INTERVAL '1 second')
			ON CONFLICT (stream_id, session_id) DO UPDATE SET presence_id = EXCLUDED.presence_id,
			connection_id = EXCLUDED.connection_id, access_hash = EXCLUDED.access_hash, joined_sequence = EXCLUDED.joined_sequence,
			status = CASE WHEN p.presence_id = EXCLUDED.presence_id THEN p.status ELSE EXCLUDED.status END,
			hidden = CASE WHEN p.presence_id = EXCLUDED.presence_id THEN p.hidden ELSE EXCLUDED.hidden END,
			expires_at = EXCLUDED.expires_at`, stream, user.SessionID, result.presence, result.lease.connection, access[:],
			status.Status, status.Hidden, joined, int(streamLease/time.Second))
		if err != nil {
			return streamSession{}, err
		}
		return result, markLive(ctx, tx, streamTopic(stream))
	})
}

func (s *Store) renewRealtimeStream(ctx context.Context, key streamLeaseKey) error {
	result, err := s.db.ExecContext(ctx, `UPDATE realtime_stream_members p SET expires_at = statement_timestamp() + $4 * INTERVAL '1 second'
		WHERE p.stream_id = $1 AND p.session_id = $2 AND p.connection_id = $3 AND EXISTS (
		SELECT 1`+liveStreamMembers+` AND p.session_id = $2 AND p.connection_id = $3)
		AND EXISTS (SELECT 1 FROM realtime_streams WHERE id = $1 AND expires_at > statement_timestamp())`,
		key.stream, key.session, key.connection, int(streamLease/time.Second))
	if err != nil {
		return err
	}
	if changed, err := result.RowsAffected(); err != nil || changed == 0 {
		return errors.Join(ErrUnauthorized, err)
	}
	return nil
}

func (s *Store) changeRealtimeStreamMembership(ctx context.Context, stream, presence string, user Identity, access [32]byte,
	status *RealtimeStreamStatus) error {
	if !validStreamID(stream) || !validStreamID(presence) || status != nil && !validStreamStatus(*status) {
		return ErrInvalid
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if _, err := lockStream(ctx, tx, stream); err != nil {
			return struct{}{}, err
		}
		var current RealtimeStreamStatus
		err := tx.QueryRowContext(ctx, `SELECT p.status, p.hidden`+liveStreamMembers+`
			AND p.session_id = $2 AND a.id = $3 AND auth.access_hash = $4 AND p.presence_id = $5`,
			stream, user.SessionID, user.ID, access[:], presence).Scan(&current.Status, &current.Hidden)
		if IsMissing(err) {
			return struct{}{}, ErrForbidden
		}
		if err != nil || status != nil && current == *status {
			return struct{}{}, err
		}
		var result sql.Result
		if status == nil {
			result, err = tx.ExecContext(ctx, `DELETE FROM realtime_stream_members WHERE stream_id = $1 AND presence_id = $2`, stream, presence)
		} else {
			result, err = tx.ExecContext(ctx, `UPDATE realtime_stream_members SET status = $3, hidden = $4
				WHERE stream_id = $1 AND presence_id = $2`, stream, presence, status.Status, status.Hidden)
		}
		return struct{}{}, markLiveChange(ctx, tx, streamTopic(stream), result, err)
	})
	return err
}

func (s *Store) pruneRealtimeStreams(ctx context.Context) error {
	_, streams := s.db.ExecContext(ctx, `DELETE FROM realtime_streams WHERE id IN (
		SELECT id FROM realtime_streams WHERE expires_at <= statement_timestamp() ORDER BY expires_at LIMIT 64 FOR UPDATE SKIP LOCKED)`)
	_, members := s.db.ExecContext(ctx, `DELETE FROM realtime_stream_members WHERE presence_id IN (
		SELECT presence_id FROM realtime_stream_members WHERE expires_at <= statement_timestamp()
		ORDER BY expires_at LIMIT 1024 FOR UPDATE SKIP LOCKED)`)
	_, messages := s.db.ExecContext(ctx, `DELETE FROM realtime_stream_messages WHERE (stream_id, reliable, sequence) IN (
		SELECT stream_id, reliable, sequence FROM realtime_stream_messages WHERE expires_at <= statement_timestamp()
		ORDER BY expires_at LIMIT 4096 FOR UPDATE SKIP LOCKED)`)
	_, topics := s.db.ExecContext(ctx, `DELETE FROM live_topics WHERE topic IN (
		SELECT live.topic FROM live_topics live WHERE live.topic LIKE 'stream:%' AND NOT EXISTS (
			SELECT 1 FROM realtime_streams s WHERE s.id = substring(live.topic FROM 8))
		ORDER BY live.topic LIMIT 1024 FOR UPDATE SKIP LOCKED)`)
	return errors.Join(streams, members, messages, topics)
}
