package streams

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/topics"
)

const RenewEvery = 8 * time.Second
const LeaseDuration = 3 * RenewEvery

type Lease struct {
	Stream, Session, Connection string
}

type Resume struct {
	Presence string
	After    int64
}

type Session struct {
	Lease    Lease
	Presence string
	After    int64
	Latest   int64
	Resumed  bool
}

func Join(ctx context.Context, db *sql.DB, stream string, user identity.Identity, access [32]byte,
	status MemberStatus, cursor Resume) (Session, error) {
	if !ValidID(stream) || !ValidStatus(status) {
		return Session{}, ErrInvalid
	}
	return postgres.InTx(ctx, db, func(tx *sql.Tx) (Session, error) {
		head, err := lockStream(ctx, tx, stream)
		if err != nil {
			return Session{}, err
		}
		var allowed bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM realtime_stream_accounts
			WHERE stream_id = $1 AND account_id = a.id) FROM auth_sessions auth JOIN accounts a ON a.id = auth.account_id
			WHERE auth.id = $2 AND a.id = $3 AND auth.access_hash = $4 AND auth.scope = 'game' AND auth.revoked_at IS NULL
			AND auth.access_expires > statement_timestamp() AND a.deletion_requested_at IS NULL
			AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())`,
			stream, user.SessionID, user.ID, access[:]).Scan(&allowed)
		if postgres.IsMissing(err) {
			return Session{}, identity.ErrUnauthorized
		}
		if err != nil {
			return Session{}, err
		}
		if !allowed {
			return Session{}, identity.ErrForbidden
		}
		result := Session{Lease: Lease{stream, user.SessionID, rand.Text()}, After: head.Reliable, Latest: head.Latest}
		var alreadyActive bool
		var active int
		if err := tx.QueryRowContext(ctx, `SELECT count(*), COALESCE(bool_or(p.session_id = $2), false)`+LiveMembersSQL,
			stream, user.SessionID).Scan(&active, &alreadyActive); err != nil {
			return Session{}, err
		}
		if !alreadyActive && active >= MemberLimit {
			return Session{}, ErrRateLimited
		}
		var joined int64
		err = tx.QueryRowContext(ctx, `SELECT presence_id, joined_sequence FROM realtime_stream_members
			WHERE stream_id = $1 AND session_id = $2 AND expires_at > statement_timestamp()`, stream, user.SessionID).Scan(&result.Presence, &joined)
		if err != nil && !postgres.IsMissing(err) {
			return Session{}, err
		}
		if postgres.IsMissing(err) {
			result.Presence, joined = rand.Text(), head.Reliable
		}
		if cursor.Presence == result.Presence && cursor.After >= joined && cursor.After <= head.Reliable {
			result.After, result.Resumed = cursor.After, true
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO realtime_stream_members AS p
			(stream_id, session_id, presence_id, connection_id, access_hash, status, hidden, joined_sequence, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, statement_timestamp() + $9 * INTERVAL '1 second')
			ON CONFLICT (stream_id, session_id) DO UPDATE SET presence_id = EXCLUDED.presence_id,
			connection_id = EXCLUDED.connection_id, access_hash = EXCLUDED.access_hash, joined_sequence = EXCLUDED.joined_sequence,
			status = CASE WHEN p.presence_id = EXCLUDED.presence_id THEN p.status ELSE EXCLUDED.status END,
			hidden = CASE WHEN p.presence_id = EXCLUDED.presence_id THEN p.hidden ELSE EXCLUDED.hidden END,
			expires_at = EXCLUDED.expires_at`, stream, user.SessionID, result.Presence, result.Lease.Connection, access[:],
			status.Status, status.Hidden, joined, int(LeaseDuration/time.Second))
		if err != nil {
			return Session{}, err
		}
		return result, topics.Advance(ctx, tx, Topic(stream))
	})
}

func Renew(ctx context.Context, db *sql.DB, key Lease) error {
	result, err := db.ExecContext(ctx, `UPDATE realtime_stream_members p SET expires_at = statement_timestamp() + $4 * INTERVAL '1 second'
		WHERE p.stream_id = $1 AND p.session_id = $2 AND p.connection_id = $3 AND EXISTS (
		SELECT 1`+LiveMembersSQL+` AND p.session_id = $2 AND p.connection_id = $3)
		AND EXISTS (SELECT 1 FROM realtime_streams WHERE id = $1 AND expires_at > statement_timestamp())`,
		key.Stream, key.Session, key.Connection, int(LeaseDuration/time.Second))
	if err != nil {
		return err
	}
	if changed, err := result.RowsAffected(); err != nil || changed == 0 {
		return errors.Join(identity.ErrUnauthorized, err)
	}
	return nil
}

func ChangeMembership(ctx context.Context, db *sql.DB, stream, presence string, user identity.Identity, access [32]byte,
	status *MemberStatus) error {
	if !ValidID(stream) || !ValidID(presence) || status != nil && !ValidStatus(*status) {
		return ErrInvalid
	}
	_, err := postgres.InTx(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		if _, err := lockStream(ctx, tx, stream); err != nil {
			return struct{}{}, err
		}
		var current MemberStatus
		err := tx.QueryRowContext(ctx, `SELECT p.status, p.hidden`+LiveMembersSQL+`
			AND p.session_id = $2 AND a.id = $3 AND auth.access_hash = $4 AND p.presence_id = $5`,
			stream, user.SessionID, user.ID, access[:], presence).Scan(&current.Status, &current.Hidden)
		if postgres.IsMissing(err) {
			return struct{}{}, identity.ErrForbidden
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
		return struct{}{}, topics.AdvanceOnChange(ctx, tx, Topic(stream), result, err)
	})
	return err
}
