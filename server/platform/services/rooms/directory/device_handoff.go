package directory

import (
	"context"
	"crypto/sha256"
	"database/sql"
)

type DeviceSeat struct {
	Room      string
	Character string
	Session   string
}

// HeldDeviceSeatTx includes a recoverable checkpoint even if the host's lease
// has elapsed. The account lock orders this read with concurrent admission.
func HeldDeviceSeatTx(ctx context.Context, tx *sql.Tx, account string) (DeviceSeat, error) {
	var seat DeviceSeat
	err := tx.QueryRowContext(ctx, `SELECT s.room_id,s.character_id,s.access_session_id FROM hosted_seats s
		JOIN characters c ON c.id=s.character_id JOIN accounts a ON a.id=c.account_id
		JOIN hosted_rooms r ON r.id=s.room_id JOIN room_hosts h ON h.id=r.host_id
		JOIN auth_sessions login ON login.id=s.access_session_id AND login.account_id=a.id
		WHERE a.id=$1 AND s.access_generation=a.room_access_generation AND login.scope='game'
		AND login.revoked_at IS NULL AND NOT login.room_access_revoked AND login.refresh_expires>statement_timestamp()
		AND (r.recovery_ready AND h.lease_until>statement_timestamp() OR `+roomRetainsCheckpoint+`)
		ORDER BY s.character_id LIMIT 1`, account).Scan(&seat.Room, &seat.Character, &seat.Session)
	if isMissing(err) {
		return DeviceSeat{}, nil
	}
	return seat, err
}

// RebindDeviceSeatsTx transfers existing directory and saved-world bindings.
// A resume hash override is applied when a former checkpoint is restored.
func RebindDeviceSeatsTx(ctx context.Context, tx *sql.Tx, account, previous, next string,
	generation int64, resume [sha256.Size]byte) error {
	if _, err := tx.ExecContext(ctx, `UPDATE hosted_seats s SET access_session_id=$3,access_generation=$4,takeover_resume_hash=$5
		FROM characters c WHERE c.id=s.character_id AND c.account_id=$1 AND s.access_session_id=$2`,
		account, previous, next, generation, resume[:]); err != nil {
		return err
	}
	// A completed departure can still prove the source of an activity return.
	// Change its session binding without granting a new membership token.
	if _, err := tx.ExecContext(ctx, `UPDATE personal_world_memberships m SET session_id=$3,updated_at=statement_timestamp()
		FROM characters c WHERE c.id=m.character_id AND c.account_id=$1 AND m.session_id=$2
		AND (m.token<>'' OR m.entered_at IS NOT NULL)`,
		account, previous, next); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE personal_world_visit_requests SET applicant_session=$3
		WHERE account_id=$1 AND applicant_session=$2`, account, previous, next)
	return err
}

func (r Repository) DeviceSeatBound(ctx context.Context, authorityHost, incarnation, room, character, session string,
	generation int64, resume [sha256.Size]byte) (bool, error) {
	var allowed bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM hosted_seats s JOIN hosted_rooms r ON r.id=s.room_id
		JOIN room_hosts h ON h.id=r.host_id WHERE r.id=$3 AND s.character_id=$4 AND s.access_session_id=$5
		AND s.access_generation=$6 AND s.takeover_resume_hash=$7 AND h.id=$1 AND h.incarnation=$2
		AND h.lease_until>statement_timestamp() AND r.recovery_ready)`, authorityHost, incarnation, room, character, session, generation, resume[:]).Scan(&allowed)
	return allowed, err
}
