// Package gameaccess revokes game credentials and their room access.
package gameaccess

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/accesschanges"
)

// RevokeGameSessionTx invalidates one game login and its right to a room seat.
// The caller locks the affected account and authorizes the change.
func RevokeGameSessionTx(ctx context.Context, tx *sql.Tx, account, session string) (int64, error) {
	var active, seatRevoked bool
	err := tx.QueryRowContext(ctx, `WITH target AS MATERIALIZED (
		SELECT id, revoked_at IS NULL AS active, room_access_revoked FROM auth_sessions
		WHERE account_id = $1 AND id = $2 AND scope = 'game' FOR UPDATE
	), revoked AS (
		UPDATE auth_sessions s SET revoked_at = COALESCE(s.revoked_at, statement_timestamp()), room_access_revoked = TRUE
		FROM target t WHERE s.id = t.id AND (t.active OR NOT t.room_access_revoked) RETURNING s.id
	), offline AS (
		DELETE FROM account_presence p USING revoked WHERE p.session_id = revoked.id
	) SELECT active, room_access_revoked FROM target`, account, session).Scan(&active, &seatRevoked)
	if err != nil || !active && seatRevoked {
		return 0, err
	}
	var count int64
	if active {
		count = 1
	}
	return count, accesschanges.RecordTx(ctx, tx, account)
}

// RevokeAccountGameSessionsTx invalidates all existing room grants and closes
// active game logins. The caller locks the account before revocation.
func RevokeAccountGameSessionsTx(ctx context.Context, tx *sql.Tx, account string) (int64, error) {
	if _, err := tx.ExecContext(ctx, `UPDATE accounts SET room_access_generation = room_access_generation + 1 WHERE id = $1`, account); err != nil {
		return 0, err
	}
	return revokeGameSessions(ctx, tx, account, "", true)
}

// RevokeProviderGameSessionsTx removes a provider's game access, including
// grants left by sessions that had already logged out.
func RevokeProviderGameSessionsTx(ctx context.Context, tx *sql.Tx, account, provider string) (int64, error) {
	return revokeGameSessions(ctx, tx, account, provider, false)
}

func revokeGameSessions(ctx context.Context, tx *sql.Tx, account, provider string, all bool) (int64, error) {
	var count int64
	err := tx.QueryRowContext(ctx, `WITH targets AS MATERIALIZED (
		SELECT id, revoked_at IS NULL AS active FROM auth_sessions WHERE account_id = $1 AND scope = 'game'
		AND ($3 AND revoked_at IS NULL OR NOT $3 AND platform_key = $2 AND NOT room_access_revoked)
		ORDER BY id FOR UPDATE
	), revoked AS (
		UPDATE auth_sessions s SET revoked_at = COALESCE(s.revoked_at, statement_timestamp()), room_access_revoked = TRUE
		FROM targets t WHERE t.id = s.id RETURNING s.id, t.active
	), offline AS (
		DELETE FROM account_presence p USING revoked WHERE p.session_id = revoked.id
	)
	SELECT COUNT(*) FILTER (WHERE active) FROM revoked`, account, provider, all).Scan(&count)
	if err != nil {
		return 0, err
	}
	return count, accesschanges.RecordTx(ctx, tx, account)
}
