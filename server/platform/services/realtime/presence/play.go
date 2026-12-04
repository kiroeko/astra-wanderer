package presence

import (
	"context"
	"database/sql"
	"slices"
)

// RenewLiveSeats projects sessions whose room authority has welcomed their
// realtime link. Heartbeats sent by a player cannot extend play_until.
func RenewLiveSeats(ctx context.Context, db *sql.DB, sessions []string) error {
	for group := range slices.Chunk(sessions, 256) {
		if _, err := db.ExecContext(ctx, `INSERT INTO account_presence(session_id,account_id,expires_at,play_until)
			SELECT s.id,s.account_id,statement_timestamp()+interval '6 seconds',statement_timestamp()+interval '6 seconds'
			FROM auth_sessions s JOIN accounts a ON a.id=s.account_id
			WHERE s.id=ANY($1::varchar[]) AND s.scope='game' AND s.revoked_at IS NULL AND NOT s.room_access_revoked
				AND s.access_expires>statement_timestamp() AND a.deletion_requested_at IS NULL
				AND (a.banned_until IS NULL OR a.banned_until<=statement_timestamp())
			ORDER BY s.id ON CONFLICT(session_id) DO UPDATE
			SET play_until=GREATEST(account_presence.play_until,EXCLUDED.play_until),
				expires_at=GREATEST(account_presence.expires_at,EXCLUDED.expires_at)`, group); err != nil {
			return err
		}
	}
	return nil
}
