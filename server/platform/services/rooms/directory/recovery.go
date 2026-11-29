package directory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// The checkpoint must be recent relative to the last renewed source lease.
// A replacement that dies before publication may relay the staged image
// until the original retention expires.
const recentRecoveryImage = `cp.tick >= r.checkpoint_min_tick AND (NOT r.recovery_ready OR cp.recover_until >= h.lease_until + $2 * INTERVAL '1 second')
	AND ` + checkpointWorldBoundary

const eligibleRecoverySource = `(h.lease_until <= clock_timestamp() OR
	(NOT r.recovery_ready AND r.recovery_claim_until <= clock_timestamp()))`

func (r Repository) RecoveryCandidates(ctx context.Context, modes, fingerprints []string, lagSeconds int64, after string, limit int) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT r.id FROM hosted_rooms r JOIN room_hosts h ON r.host_id = h.id
		JOIN hosted_room_checkpoints cp ON cp.room_id = r.id AND cp.holder_incarnation = h.incarnation
		JOIN unnest($1::text[], $5::text[]) AS supported(mode_key, fingerprint)
			ON supported.mode_key = r.mode_key AND supported.fingerprint = cp.mode_fingerprint
		WHERE r.checkpoint_enabled AND `+eligibleRecoverySource+`
		AND cp.recover_until > clock_timestamp() AND `+recentRecoveryImage+`
		ORDER BY (r.id <= $3), r.id LIMIT $4`, modes, lagSeconds, after, limit, fingerprints)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

type RetainedCheckpoint struct {
	Room, Mode, Source, Incarnation string
	Fingerprint                     string
	Data                            []byte
	Digest                          [sha256.Size]byte
	View                            RoomView
	RequestKey                      string
	Original                        CreateRoom
	MatchRoom                       bool
	RecoverUntil                    time.Time
}

// LoadRetainedCheckpoint reads a checkpoint for staging and does not transfer authority.
func (r Repository) LoadRetainedCheckpoint(ctx context.Context, room string, lagSeconds int64,
	modeFingerprints map[string]string) (RetainedCheckpoint, error) {
	var candidate RetainedCheckpoint
	var world string
	var digest, snapshot, original []byte
	fingerprints, err := json.Marshal(modeFingerprints)
	if err != nil {
		return RetainedCheckpoint{}, err
	}
	err = r.db.QueryRowContext(ctx, `SELECT r.id, r.mode_key, h.id, h.incarnation, cp.mode_fingerprint, cp.checkpoint, cp.digest,
		r.snapshot, COALESCE(r.request_id,''), COALESCE(r.create_request,'null'::jsonb), r.match_room, cp.recover_until, COALESCE(r.world_id, '')
		FROM hosted_rooms r JOIN room_hosts h ON r.host_id = h.id
		JOIN hosted_room_checkpoints cp ON cp.room_id = r.id AND cp.holder_incarnation = h.incarnation
		WHERE r.id = $1 AND r.checkpoint_enabled AND `+eligibleRecoverySource+` AND cp.recover_until > clock_timestamp()
		AND cp.mode_fingerprint = COALESCE($3::jsonb ->> r.mode_key, '') AND `+recentRecoveryImage, room, lagSeconds, string(fingerprints)).
		Scan(&candidate.Room, &candidate.Mode, &candidate.Source, &candidate.Incarnation, &candidate.Fingerprint, &candidate.Data, &digest,
			&snapshot, &candidate.RequestKey, &original, &candidate.MatchRoom, &candidate.RecoverUntil, &world)
	if isMissing(err) {
		return RetainedCheckpoint{}, ErrNotFound
	}
	if err != nil {
		return RetainedCheckpoint{}, err
	}
	candidate.Digest = sha256.Sum256(candidate.Data)
	if !bytes.Equal(candidate.Digest[:], digest) {
		return RetainedCheckpoint{}, fmt.Errorf("stored room recovery checkpoint checksum differs: %w", ErrConflict)
	}
	if err := json.Unmarshal(snapshot, &candidate.View); err != nil || candidate.View.ID != candidate.Room ||
		candidate.View.Mode != candidate.Mode || candidate.View.WorldID != world {
		return RetainedCheckpoint{}, fmt.Errorf("invalid stored room metadata: %w", ErrConflict)
	}
	if err := json.Unmarshal(original, &candidate.Original); err != nil {
		return RetainedCheckpoint{}, fmt.Errorf("invalid stored create request: %w", ErrConflict)
	}
	return candidate, nil
}

type RecoveryClaim struct {
	Room, Token, Fingerprint string
	Digest                   [sha256.Size]byte
}

func recoveryClaimExistsTx(ctx context.Context, tx *sql.Tx, host, incarnation string, claim RecoveryClaim) (bool, error) {
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM hosted_rooms r JOIN hosted_room_checkpoints cp ON cp.room_id = r.id
		WHERE r.id = $1 AND r.host_id = $2 AND r.recovery_claim = $3 AND cp.holder_incarnation = $4 AND cp.digest = $5
		AND cp.tick >= r.checkpoint_min_tick AND cp.mode_fingerprint = $6 AND cp.recover_until > clock_timestamp()
		AND (r.recovery_ready OR r.recovery_claim_until > clock_timestamp()) AND `+checkpointWorldBoundary+`)`,
		claim.Room, host, claim.Token, incarnation, claim.Digest[:], claim.Fingerprint).Scan(&exists)
	return exists, err
}

type recoverySource struct {
	Room, Mode, Host, Incarnation, Fingerprint string
	Epoch, Tick, Revision                      uint64
	Digest                                     [sha256.Size]byte
	Principals                                 []string
}

// lockRecoverySource verifies the exact source image after both host rows
// have been locked. The caller revalidates placement before claiming it.
func lockRecoverySource(ctx context.Context, tx *sql.Tx, source recoverySource, lagSeconds int64) (owner, world string, err error) {
	err = tx.QueryRowContext(ctx, `SELECT r.owner_id, COALESCE(r.world_id, '') FROM hosted_rooms r JOIN room_hosts h ON h.id = r.host_id
		JOIN hosted_room_checkpoints cp ON cp.room_id = r.id AND cp.holder_incarnation = h.incarnation
		WHERE r.id = $1 AND r.mode_key = $2 AND r.checkpoint_enabled AND h.id = $3 AND h.incarnation = $4
		AND `+eligibleRecoverySource+` AND cp.recover_until > clock_timestamp()
		AND cp.room_epoch = $5 AND cp.tick = $6 AND cp.tick >= r.checkpoint_min_tick AND cp.digest = $7 AND cp.mode_fingerprint = $9
		AND cp.world_revision = $10 AND cp.principals = $11
		AND (NOT r.recovery_ready OR cp.recover_until >= h.lease_until + $8 * INTERVAL '1 second') FOR UPDATE OF r, cp`,
		source.Room, source.Mode, source.Host, source.Incarnation, source.Epoch, source.Tick, source.Digest[:], lagSeconds, source.Fingerprint,
		source.Revision, source.Principals).Scan(&owner, &world)
	if isMissing(err) {
		err = ErrConflict
	}
	return owner, world, err
}

// DropAbandonedRecoveryStages removes only staged rooms, including ones
// whose most recent claimant is still live.
func (r Repository) DropAbandonedRecoveryStages(ctx context.Context) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM hosted_rooms r USING (
		SELECT r.id FROM hosted_rooms r JOIN hosted_room_checkpoints cp ON cp.room_id = r.id
		WHERE NOT r.recovery_ready AND (cp.recover_until <= clock_timestamp() OR cp.tick < r.checkpoint_min_tick
			OR NOT `+checkpointWorldBoundary+`)
		ORDER BY r.id LIMIT 32 FOR UPDATE OF r SKIP LOCKED
	) expired WHERE r.id = expired.id AND NOT r.recovery_ready`)
	return err
}

func (r Repository) RecoveringWorld(ctx context.Context, owner, mode string) (bool, error) {
	var recovering bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM hosted_rooms r JOIN room_hosts h ON h.id = r.host_id
		WHERE r.owner_id = $1 AND r.mode_key = $2 AND r.parent_room_id IS NULL AND r.world_id IS NOT NULL
		AND (NOT r.recovery_ready OR h.lease_until <= clock_timestamp()) AND `+roomRetainsCheckpoint+`)`,
		owner, mode).Scan(&recovering)
	return recovering, err
}

func checkpointRootCanMoveTx(ctx context.Context, tx *sql.Tx, room string) (bool, error) {
	var movable bool
	err := tx.QueryRowContext(ctx, `SELECT `+checkpointRootCanMove+` FROM hosted_rooms r WHERE r.id = $1`, room).Scan(&movable)
	return movable, err
}
