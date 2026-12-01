package directory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// RecoveryAuthority describes the replacement's lease and enabled rulesets.
type RecoveryAuthority struct {
	Host, Incarnation      string
	Rulesets, Fingerprints map[string]string
}

type RecoveryImage struct {
	netcode.RecoveryCheckpointIdentity
	Data   []byte
	Digest [sha256.Size]byte
}

// SaveRewardCheckpointTx records the authority image in the reward's transaction.
func SaveRewardCheckpointTx(ctx context.Context, tx *sql.Tx, image RecoveryImage, incarnation, mode string, retention time.Duration) error {
	var host string
	if err := tx.QueryRowContext(ctx, `SELECT host_id FROM hosted_rooms WHERE id = $1`, image.Room).Scan(&host); err != nil {
		return recoveryOwnershipError(err)
	}
	if err := lockRecoveryHost(ctx, tx, host, incarnation, true); err != nil {
		return err
	}
	var room string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM hosted_rooms WHERE id = $1 AND host_id = $2 AND mode_key = $3
		AND checkpoint_enabled AND recovery_ready FOR UPDATE`, image.Room, host, mode).Scan(&room); err != nil {
		return recoveryOwnershipError(err)
	}
	// Pending admissions and account changes continue to be resolved by the
	// room. The destination revalidates all present seats before it publishes.
	return saveRoomCheckpoint(ctx, tx, image, host, incarnation, retention)
}

// SaveCheckpointTx saves a gated checkpoint under the existing live authority.
func SaveCheckpointTx(ctx context.Context, tx *sql.Tx, authority RecoveryAuthority, image RecoveryImage, retention time.Duration) error {
	if err := lockRecoveryHost(ctx, tx, authority.Host, authority.Incarnation, true); err != nil {
		return err
	}
	var mode, world, owner string
	if err := tx.QueryRowContext(ctx, `SELECT mode_key, COALESCE(world_id, ''), owner_id FROM hosted_rooms WHERE id = $1 AND host_id = $2
		AND checkpoint_enabled AND recovery_ready FOR UPDATE`, image.Room, authority.Host).Scan(&mode, &world, &owner); err != nil {
		return recoveryOwnershipError(err)
	}
	if authority.Rulesets[mode] != image.Ruleset {
		return ErrInvalid
	}
	if _, err := validateCheckpointPlacement(ctx, tx, world, owner, mode, image.RecoveryCheckpointIdentity); err != nil {
		return err
	}
	return saveRoomCheckpoint(ctx, tx, image, authority.Host, authority.Incarnation, retention)
}

// The caller has locked the live host generation and its room directory row.
func saveRoomCheckpoint(ctx context.Context, tx *sql.Tx, image RecoveryImage, host, incarnation string, retention time.Duration) error {
	result, err := tx.ExecContext(ctx, `INSERT INTO hosted_room_checkpoints
		(room_id, holder_incarnation, mode_fingerprint, room_epoch, tick, world_revision, principals, digest, checkpoint, recover_until)
		SELECT r.id, h.incarnation, COALESCE(h.mode_fingerprints ->> r.mode_key, ''), $3, $4, $9, $10, $5, $6,
			clock_timestamp() + $7 * INTERVAL '1 second'
		FROM hosted_rooms r JOIN room_hosts h ON h.id = r.host_id
		WHERE r.id = $1 AND h.id = $2 AND h.incarnation = $8 AND h.lease_until > clock_timestamp() AND $4 >= r.checkpoint_min_tick
		ON CONFLICT (room_id) DO UPDATE SET tick = EXCLUDED.tick, world_revision = EXCLUDED.world_revision,
		principals = EXCLUDED.principals, digest = EXCLUDED.digest, checkpoint = EXCLUDED.checkpoint, recover_until = EXCLUDED.recover_until
		WHERE hosted_room_checkpoints.holder_incarnation = EXCLUDED.holder_incarnation
		AND hosted_room_checkpoints.mode_fingerprint = EXCLUDED.mode_fingerprint
		AND hosted_room_checkpoints.room_epoch = EXCLUDED.room_epoch AND hosted_room_checkpoints.tick < EXCLUDED.tick`,
		image.Room, host, image.Epoch, image.Tick, image.Digest[:], image.Data,
		int64(retention/time.Second), incarnation, image.WorldRevision, image.Principals)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil || changed != 0 {
		return err
	}
	var previous []byte
	if err := tx.QueryRowContext(ctx, `SELECT cp.digest FROM hosted_room_checkpoints cp
		JOIN hosted_rooms r ON r.id = cp.room_id JOIN room_hosts h ON h.id = r.host_id
		WHERE cp.room_id = $1 AND h.id = $2 AND h.incarnation = $3 AND cp.holder_incarnation = h.incarnation
		AND cp.tick >= r.checkpoint_min_tick AND cp.mode_fingerprint = COALESCE(h.mode_fingerprints ->> r.mode_key, '')
		AND h.lease_until > clock_timestamp() AND cp.recover_until > clock_timestamp()`, image.Room, host, incarnation).Scan(&previous); err != nil {
		return recoveryOwnershipError(err)
	}
	if !bytes.Equal(previous, image.Digest[:]) {
		return ErrConflict
	}
	return nil
}

func lockRecoveryHost(ctx context.Context, tx *sql.Tx, id, incarnation string, changingCheckpoint bool) error {
	const liveHost = `SELECT id FROM room_hosts WHERE id = $1 AND incarnation = $2 AND lease_until > clock_timestamp() AND role <> 'matchmaker'`
	lock := ` FOR SHARE`
	if changingCheckpoint {
		lock = ` FOR UPDATE`
	}
	var host string
	err := tx.QueryRowContext(ctx, liveHost+lock, id, incarnation).Scan(&host)
	return recoveryOwnershipError(err)
}

// ClaimRecoveryTx transfers the checkpoint to a fenced, hidden destination.
func ClaimRecoveryTx(ctx context.Context, tx *sql.Tx, authority RecoveryAuthority, candidate RetainedCheckpoint, token string,
	identity netcode.RecoveryCheckpointIdentity, lagSeconds int64, stageWindow time.Duration) (RecoveryClaim, error) {
	locked, err := lockRecoveryHosts(ctx, tx, candidate.Source, authority.Host)
	if err != nil {
		return RecoveryClaim{}, err
	}
	if !slices.Contains(locked, authority.Host) {
		return RecoveryClaim{}, ErrUnavailable
	}
	var lease time.Time
	var capacity int
	if err := tx.QueryRowContext(ctx, `SELECT lease_until, max_rooms FROM room_hosts WHERE id = $1 AND incarnation = $2
		AND COALESCE(mode_fingerprints ->> $3::text, '') = $4
		AND lease_until > clock_timestamp() AND accepts_rooms AND NOT placement_paused AND NOT load_high AND role <> 'matchmaker'`,
		authority.Host, authority.Incarnation, candidate.Mode, candidate.Fingerprint).Scan(&lease, &capacity); err != nil {
		return RecoveryClaim{}, recoveryOwnershipError(err)
	}
	claim := RecoveryClaim{Room: candidate.Room, Token: token, Fingerprint: candidate.Fingerprint, Digest: candidate.Digest}
	existing, err := recoveryClaimExistsTx(ctx, tx, authority.Host, authority.Incarnation, claim)
	if err != nil {
		return RecoveryClaim{}, err
	}
	if existing {
		return claim, nil
	}
	if candidate.Source != authority.Host && len(locked) != 2 {
		return RecoveryClaim{}, ErrUnavailable
	}
	var used int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM hosted_rooms WHERE host_id = $1`, authority.Host).Scan(&used); err != nil {
		return RecoveryClaim{}, err
	}
	if used >= capacity && candidate.Source != authority.Host {
		return RecoveryClaim{}, netcode.ErrRoomBusy
	}
	if err := checkRecoveryCandidate(ctx, tx, candidate, identity, lagSeconds); err != nil {
		return RecoveryClaim{}, err
	}
	changed, err := tx.ExecContext(ctx, `UPDATE hosted_rooms SET host_id = $1, recovery_ready = FALSE, recovery_claim = $2,
		recovery_claim_until = clock_timestamp() + $5 * INTERVAL '1 second' WHERE id = $3 AND clock_timestamp() < $4
		AND EXISTS (SELECT 1 FROM hosted_room_checkpoints cp WHERE cp.room_id = $3 AND cp.recover_until > clock_timestamp())`,
		authority.Host, token, candidate.Room, lease, int64(stageWindow/time.Second))
	if err := requireRecoveryRow(changed, err); err != nil {
		return RecoveryClaim{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE hosted_room_checkpoints SET holder_incarnation = $1 WHERE room_id = $2`,
		authority.Incarnation, candidate.Room); err != nil {
		return RecoveryClaim{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM room_listings WHERE room_id = $1`, candidate.Room); err != nil {
		return RecoveryClaim{}, err
	}
	if !candidate.View.Unlisted {
		return claim, MarkModeChanged(ctx, tx, candidate.Mode)
	}
	return claim, nil
}

func checkRecoveryCandidate(ctx context.Context, tx *sql.Tx, candidate RetainedCheckpoint,
	identity netcode.RecoveryCheckpointIdentity, lagSeconds int64) error {
	owner, world, err := lockRecoverySource(ctx, tx, recoverySource{
		Room: candidate.Room, Mode: candidate.Mode, Host: candidate.Source, Incarnation: candidate.Incarnation,
		Fingerprint: candidate.Fingerprint, Epoch: identity.Epoch, Tick: uint64(identity.Tick), Revision: identity.WorldRevision,
		Digest: candidate.Digest, Principals: identity.Principals,
	}, lagSeconds)
	if err != nil {
		return err
	}
	if owner != candidate.View.Owner || world != candidate.View.WorldID {
		return ErrConflict
	}
	if err := lockRecoveryOwner(ctx, tx, owner); err != nil {
		return err
	}
	if err := checkRecoveryResultBoundary(ctx, tx, identity); err != nil {
		return err
	}
	_, err = validateCheckpointPlacement(ctx, tx, world, owner, candidate.Mode, identity)
	return err
}

// PublishRecoveryTx verifies the staged image and seats against current
// authority. prepare binds runtime state within this transaction before
// the endpoint is exposed.
func PublishRecoveryTx(ctx context.Context, tx *sql.Tx, authority RecoveryAuthority, claim RecoveryClaim, roomEpoch uint64,
	ready Occupancy, node Node, prepare func(*sql.Tx, []RecoverySeatAccess) error) error {
	endpoint, err := json.Marshal(node)
	if err != nil {
		return err
	}
	occupancy, err := json.Marshal(ready)
	if err != nil {
		return err
	}
	if err := lockRecoveryHost(ctx, tx, authority.Host, authority.Incarnation, false); err != nil {
		return err
	}
	var owner, mode, world string
	var published, unlisted bool
	if err := tx.QueryRowContext(ctx, `SELECT r.owner_id, r.mode_key, r.recovery_ready, r.unlisted, COALESCE(r.world_id, '')
		FROM hosted_rooms r JOIN room_hosts h ON h.id = r.host_id
		WHERE r.id = $1 AND h.id = $2 AND r.recovery_claim = $3
		AND COALESCE(h.mode_fingerprints ->> r.mode_key, '') = $4
		AND (r.recovery_ready OR r.recovery_claim_until > clock_timestamp()) FOR UPDATE OF r`,
		claim.Room, authority.Host, claim.Token, claim.Fingerprint).Scan(&owner, &mode, &published, &unlisted, &world); err != nil {
		return recoveryOwnershipError(err)
	}
	if authority.Rulesets[mode] == "" || authority.Fingerprints[mode] != claim.Fingerprint {
		return ErrInvalid
	}
	if published {
		return nil
	}
	var data []byte
	var epoch uint64
	var tick netcode.Tick
	var revision uint64
	var principals []string
	scanner := pgtype.NewMap()
	if err := tx.QueryRowContext(ctx, `SELECT cp.checkpoint, cp.room_epoch, cp.tick, cp.world_revision, cp.principals FROM hosted_room_checkpoints cp
		JOIN hosted_rooms r ON r.id = cp.room_id WHERE cp.room_id = $1 AND cp.holder_incarnation = $2 AND cp.digest = $3
		AND cp.mode_fingerprint = $4 AND cp.recover_until > clock_timestamp() AND cp.tick >= r.checkpoint_min_tick FOR UPDATE OF cp`,
		claim.Room, authority.Incarnation, claim.Digest[:], claim.Fingerprint).Scan(&data, &epoch, &tick, &revision, scanner.SQLScanner(&principals)); err != nil {
		return recoveryOwnershipError(err)
	}
	identity, err := netcode.InspectRecoveryCheckpoint(data)
	if err != nil || identity.Room != claim.Room || identity.Epoch != roomEpoch || identity.Epoch != epoch ||
		identity.Tick != tick || identity.WorldRevision != revision || !slices.Equal(identity.Principals, principals) ||
		identity.Ruleset != authority.Rulesets[mode] || sha256.Sum256(data) != claim.Digest {
		return ErrConflict
	}
	if ready.Connected+ready.Reconnecting != len(identity.Principals) || ready.Reserved != 0 {
		return ErrConflict
	}
	if err := lockRecoveryOwner(ctx, tx, owner); err != nil {
		return err
	}
	if err := checkRecoveryResultBoundary(ctx, tx, identity); err != nil {
		return err
	}
	seats, err := validateCheckpointPlacement(ctx, tx, world, owner, mode, identity)
	if err != nil {
		return err
	}
	if world != "" {
		if err := attachRecoveredWorldSeats(ctx, tx, claim.Room, world, authority.Host, authority.Incarnation, identity.Principals); err != nil {
			return err
		}
	}
	if prepare != nil {
		if err := prepare(tx, seats); err != nil {
			return err
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE hosted_rooms r SET recovery_ready = TRUE, recovery_claim_until = NULL,
		snapshot = (r.snapshot || $1::jsonb) || jsonb_build_object('node', $2::jsonb)
		FROM room_hosts h JOIN hosted_room_checkpoints cp ON cp.holder_incarnation = h.incarnation
		WHERE r.id = $3 AND h.id = r.host_id AND h.incarnation = $4 AND h.lease_until > clock_timestamp()
		AND r.recovery_claim = $5 AND r.recovery_claim_until > clock_timestamp()
		AND cp.room_id = r.id AND cp.recover_until > clock_timestamp()`,
		string(occupancy), string(endpoint), claim.Room, authority.Incarnation, claim.Token)
	if err := requireRecoveryRow(result, err); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO room_listings (room_id) VALUES ($1) ON CONFLICT (room_id) DO NOTHING`, claim.Room); err != nil {
		return err
	}
	if !unlisted {
		return MarkModeChanged(ctx, tx, mode)
	}
	return nil
}

func checkRecoveryResultBoundary(ctx context.Context, tx *sql.Tx, identity netcode.RecoveryCheckpointIdentity) error {
	var newer bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM room_reward_results
		WHERE room_id = $1 AND room_epoch = $2 AND tick > $3)`, identity.Room, identity.Epoch, identity.Tick).Scan(&newer)
	if err == nil && newer {
		return fmt.Errorf("authority checkpoint predates a committed room result: %w", ErrConflict)
	}
	return err
}

func recoveryOwnershipError(err error) error {
	if isMissing(err) {
		return ErrUnavailable
	}
	return err
}

func requireRecoveryRow(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err == nil && changed != 1 {
		return ErrUnavailable
	}
	return err
}

// FencePassageCheckpointTx fences the source snapshot after moving a seat.
// A source without checkpointing needs no fence.
func FencePassageCheckpointTx(ctx context.Context, tx *sql.Tx, room string, tick uint64) error {
	_, err := updateCheckpointFence(ctx, tx, room, tick)
	return err
}

// advanceCheckpointFence requires an existing checkpoint-enabled authority.
func advanceCheckpointFence(ctx context.Context, tx *sql.Tx, room string, tick netcode.Tick) error {
	return requireRecoveryRow(updateCheckpointFence(ctx, tx, room, uint64(tick)))
}

func updateCheckpointFence(ctx context.Context, tx *sql.Tx, room string, tick uint64) (sql.Result, error) {
	return tx.ExecContext(ctx, `UPDATE hosted_rooms SET checkpoint_min_tick = GREATEST(checkpoint_min_tick, $2)
		WHERE id = $1 AND checkpoint_enabled`, room, tick)
}

func lockRecoveryOwner(ctx context.Context, tx *sql.Tx, owner string) error {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 AND deletion_requested_at IS NULL
		AND (banned_until IS NULL OR banned_until <= clock_timestamp()) FOR SHARE`, owner).Scan(&id)
	if isMissing(err) {
		return ErrForbidden
	}
	return err
}

type RecoverySeatAccess struct {
	Character, Account, Session string
	Generation                  int64
	TakeoverResumeHash          []byte
}

func readCheckpointSeats(ctx context.Context, tx *sql.Tx, room string, principals []string) ([]RecoverySeatAccess, error) {
	rows, err := tx.QueryContext(ctx, `SELECT s.character_id, a.id, COALESCE(s.access_session_id, ''), s.access_generation, s.takeover_resume_hash,
		s.access_generation = a.room_access_generation AND a.deletion_requested_at IS NULL
		AND (a.banned_until IS NULL OR a.banned_until <= clock_timestamp())
		FROM hosted_seats s JOIN characters c ON c.id = s.character_id JOIN accounts a ON a.id = c.account_id
		WHERE s.room_id = $1
		ORDER BY s.character_id FOR SHARE OF s, c, a`, room)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var seats []RecoverySeatAccess
	for rows.Next() {
		var entry RecoverySeatAccess
		var eligible bool
		if err := rows.Scan(&entry.Character, &entry.Account, &entry.Session, &entry.Generation, &entry.TakeoverResumeHash, &eligible); err != nil {
			return nil, err
		}
		if !eligible {
			return nil, ErrForbidden
		}
		seats = append(seats, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(seats) != len(principals) || !slices.EqualFunc(seats, principals, func(seat RecoverySeatAccess, principal string) bool { return seat.Character == principal }) {
		return nil, ErrConflict
	}
	for _, seat := range seats {
		if err := LockSessionAccessTx(ctx, tx, seat.Account, seat.Session); err != nil {
			return nil, err
		}
	}
	return seats, nil
}

// validateCheckpointPlacement runs after locking the authority room (and the
// source or destination host). The world lock orders its revision with world
// writes and closes the race with visitor revocation at the takeover boundary.
func validateCheckpointPlacement(ctx context.Context, tx *sql.Tx, world, owner, mode string,
	identity netcode.RecoveryCheckpointIdentity) ([]RecoverySeatAccess, error) {
	if world != "" {
		var revision uint64
		if err := tx.QueryRowContext(ctx, `SELECT revision FROM world_states WHERE id = $1 AND owner_id = $2 AND mode_key = $3
			AND personal AND format_version = 1 FOR SHARE`, world, owner, mode).Scan(&revision); err != nil {
			if isMissing(err) {
				return nil, ErrConflict
			}
			return nil, err
		}
		if identity.WorldRevision != revision || revision == 0 {
			return nil, ErrConflict
		}
		movable, err := checkpointRootCanMoveTx(ctx, tx, identity.Room)
		if err != nil {
			return nil, err
		}
		if !movable {
			return nil, ErrConflict
		}
	}
	seats, err := readCheckpointSeats(ctx, tx, identity.Room, identity.Principals)
	if err != nil || world == "" {
		return seats, err
	}
	for _, seat := range seats {
		var character string
		err := tx.QueryRowContext(ctx, `SELECT m.character_id FROM personal_world_memberships m WHERE m.character_id = $1
			AND m.world_id = $2 AND m.room_id = $3 AND m.session_id = $4 AND m.token <> ''
			AND EXISTS (SELECT 1 FROM authorized_personal_world_memberships v WHERE v.character_id=m.character_id)
			FOR SHARE OF m`, seat.Character, world, identity.Room, seat.Session).Scan(&character)
		if isMissing(err) {
			return nil, ErrForbidden
		}
		if err != nil {
			return nil, err
		}
	}
	return seats, nil
}

func attachRecoveredWorldSeats(ctx context.Context, tx *sql.Tx, room, world, host, incarnation string, principals []string) error {
	result, err := tx.ExecContext(ctx, `UPDATE personal_world_memberships SET host_id = $1, host_incarnation = $2,
		updated_at = statement_timestamp() WHERE room_id = $3 AND world_id = $4 AND character_id = ANY($5::varchar[])`,
		host, incarnation, room, world, principals)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != int64(len(principals)) {
		return ErrConflict
	}
	// Occupied or transferring linked rooms were rejected while staging. Idle
	// links belong to the old runtime and can be recreated on their next visit.
	_, err = tx.ExecContext(ctx, `DELETE FROM hosted_rooms WHERE parent_room_id = $1 AND world_id = $2`, room, world)
	return err
}
