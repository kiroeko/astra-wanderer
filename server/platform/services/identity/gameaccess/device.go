package gameaccess

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/accesschanges"
)

type sessionReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// CurrentDevice prefers an eligible held seat over online presence. Login
// calls it under the account lock. Party admission uses online presence alone.
func CurrentDevice(ctx context.Context, db sessionReader, account, heldSession string) (string, error) {
	var session string
	err := db.QueryRowContext(ctx, `SELECT s.id FROM auth_sessions s WHERE account_id=$1 AND scope='game'
		AND revoked_at IS NULL AND NOT room_access_revoked AND refresh_expires>statement_timestamp()
		AND (s.id=$2 OR EXISTS (SELECT 1 FROM online_game_presence p WHERE p.session_id=s.id))
		ORDER BY (s.id=$2) DESC,s.created_at DESC,s.id LIMIT 1`, account, heldSession).Scan(&session)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return session, err
}

// ReplaceDevicesTx commits the confirmed login switch while the account is
// locked. Older inactive logins also lose access, without taking over a seat.
func ReplaceDevicesTx(ctx context.Context, tx *sql.Tx, account, current, previous string, resume [sha256.Size]byte) (int64, bool, error) {
	if previous != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE auth_sessions SET takeover_resume_hash=$2 WHERE id=$1 AND account_id=$3`,
			current, resume[:], account); err != nil {
			return 0, false, err
		}
	}
	var changed int
	err := tx.QueryRowContext(ctx, `WITH revoked AS (
		UPDATE auth_sessions SET revoked_at=COALESCE(revoked_at,statement_timestamp()),room_access_revoked=TRUE,
			replaced_by=CASE WHEN id=$3 OR replaced_by=$3 THEN $2 END
		WHERE account_id=$1 AND id<>$2 AND scope='game' AND (revoked_at IS NULL OR replaced_by=$3)
		RETURNING id
	), offline AS (
		DELETE FROM account_presence p USING revoked r WHERE p.session_id=r.id
	) SELECT count(*) FROM revoked`, account, current, previous).Scan(&changed)
	if err != nil || changed == 0 {
		return 0, false, err
	}
	var generation int64
	if err := tx.QueryRowContext(ctx, `UPDATE accounts SET room_access_generation=room_access_generation+1 WHERE id=$1
		RETURNING room_access_generation`, account).Scan(&generation); err != nil {
		return 0, false, err
	}
	return generation, true, accesschanges.RecordTx(ctx, tx, account)
}

type DeviceReplacement struct {
	Session    string
	Generation int64
	ResumeHash [sha256.Size]byte
}

// ReplacementDevice returns a live successor only for an explicit switch.
// Chains are shortened as new devices replace a login before a host catches up.
func ReplacementDevice(ctx context.Context, db sessionReader, account, previous string) (DeviceReplacement, error) {
	var found DeviceReplacement
	var resume []byte
	err := db.QueryRowContext(ctx, `SELECT n.id,a.room_access_generation,n.takeover_resume_hash
		FROM auth_sessions o JOIN auth_sessions n ON n.id=o.replaced_by AND n.account_id=o.account_id
		JOIN accounts a ON a.id=n.account_id WHERE o.id=$1 AND o.account_id=$2 AND o.scope='game' AND n.scope='game'
		AND n.revoked_at IS NULL AND NOT n.room_access_revoked AND n.takeover_resume_hash IS NOT NULL
		AND a.deletion_requested_at IS NULL AND (a.banned_until IS NULL OR a.banned_until<=statement_timestamp())`,
		previous, account).Scan(&found.Session, &found.Generation, &resume)
	if errors.Is(err, sql.ErrNoRows) {
		return DeviceReplacement{}, nil
	}
	copy(found.ResumeHash[:], resume)
	return found, err
}
