package admission

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

// Passage binds one portal request to a specific source actor and target
// reservation on an authority generation. UDP credentials stay in the room.
type Passage struct {
	Authority      HostAuthority
	Account        string
	Session        string
	Generation     int64
	Character      string
	Request        string
	Portal         string
	Source         string
	SourceEpoch    string
	SourceActor    uint32
	Target         string
	TargetEpoch    string
	WorldID        string
	LinkedActivity bool
	ReservationEnd time.Time
	DeviceRebound  bool
	// Local checkpoint boundary after removing the source actor. The prepared
	// receipt binds the actor rather than a tick because removal can retry.
	SourceCheckpointTick uint64
}

type PassageRoute struct {
	Target    string
	Available bool
}

// RebindPassagesTx moves current passage receipts with the device's durable seat.
func RebindPassagesTx(ctx context.Context, tx *sql.Tx, account, previous, next string, generation int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE room_passages p SET session_id=$3::varchar,access_generation=$4::bigint
		FROM hosted_seats s JOIN characters c ON c.id=s.character_id
		WHERE p.character_id=s.character_id AND c.account_id=$1 AND p.session_id=$2
		AND s.access_session_id=$3::varchar AND s.access_generation=$4::bigint AND p.reservation_expires>clock_timestamp()
		AND s.room_id=CASE WHEN p.committed_at IS NULL THEN p.source_room ELSE p.target_room END`, account, previous, next, generation)
	return err
}

// LocatePassage retains the outcome after an exploration host and its rooms
// disappear. Only the account and game login that began it can resolve it.
func (r Seats) LocatePassage(ctx context.Context, account, session, character, source, portal, request string) (PassageRoute, error) {
	var route PassageRoute
	var storedSource, storedPortal, storedSession string
	err := r.db.QueryRowContext(ctx, `SELECT p.source_room, p.portal_key, p.session_id, p.target_room,
		COALESCE(h.lease_until > statement_timestamp() AND h.incarnation = p.host_incarnation
		    AND dest.recovery_ready AND p.reservation_expires > statement_timestamp(), FALSE)
		FROM room_passages p JOIN characters c ON c.id = p.character_id
		LEFT JOIN room_hosts h ON h.id = p.host_id
		LEFT JOIN hosted_rooms dest ON dest.id = p.target_room AND dest.host_id = h.id
		WHERE c.account_id = $1 AND p.character_id = $2 AND p.request_key = $3
		AND p.retained_until > statement_timestamp()`, account, character, request).
		Scan(&storedSource, &storedPortal, &storedSession, &route.Target, &route.Available)
	if errors.Is(err, sql.ErrNoRows) {
		return PassageRoute{}, nil
	}
	if err != nil {
		return PassageRoute{}, err
	}
	if storedSession != session {
		return PassageRoute{}, ErrForbidden
	}
	if storedSource != source || storedPortal != portal {
		return PassageRoute{}, ErrConflict
	}
	return route, nil
}

// PreparePassage records recovery evidence while the source still owns the seat.
// Retrying an uncertain insert validates the exact original reservation.
func (r Seats) PreparePassage(ctx context.Context, p Passage) error {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	mode, err := lockPassageAuthority(ctx, tx, p, false)
	if err != nil {
		return err
	}
	var room string
	err = tx.QueryRowContext(ctx, `SELECT room_id FROM hosted_seats
		WHERE character_id = $1 AND access_generation = $2 FOR UPDATE`, p.Character, p.Generation).Scan(&room)
	if errors.Is(err, sql.ErrNoRows) || err == nil && room != p.Source {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	var request string
	err = tx.QueryRowContext(ctx, `SELECT request_key FROM room_passages
		WHERE character_id = $1 AND request_key = $2 AND source_room = $3 AND source_epoch = $4
		AND source_actor = $5 AND portal_key = $6 AND target_room = $7 AND target_epoch = $8
		AND host_id = $9 AND host_incarnation = $10 AND session_id = $11
		AND access_generation = $12 AND reservation_expires = $13`, p.Character, p.Request, p.Source, p.SourceEpoch,
		p.SourceActor, p.Portal, p.Target, p.TargetEpoch, p.Authority.HostID, p.Authority.Incarnation, p.Session,
		p.Generation, p.ReservationEnd).Scan(&request)
	if err == nil {
		return tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := RequireOpen(ctx, tx, mode); err != nil {
		return err
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO room_passages
		(character_id, request_key, source_room, source_epoch, source_actor, portal_key, target_room,
		 target_epoch, host_id, host_incarnation, session_id, access_generation, reservation_expires)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13
		WHERE $13::timestamptz > clock_timestamp() ON CONFLICT DO NOTHING RETURNING request_key`, p.Character, p.Request, p.Source, p.SourceEpoch, p.SourceActor,
		p.Portal, p.Target, p.TargetEpoch, p.Authority.HostID, p.Authority.Incarnation, p.Session, p.Generation,
		p.ReservationEnd).Scan(&request)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// CancelPreparedPassage discards an exact intent whose final source check
// rejected the departure. A committed or different request is never changed.
func (r Seats) CancelPreparedPassage(ctx context.Context, p Passage) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM room_passages WHERE character_id = $1 AND request_key = $2
		AND source_room = $3 AND source_epoch = $4 AND source_actor = $5 AND portal_key = $6
		AND target_room = $7 AND target_epoch = $8 AND host_id = $9 AND host_incarnation = $10
		AND session_id = $11 AND access_generation = $12 AND reservation_expires = $13 AND committed_at IS NULL`,
		p.Character, p.Request, p.Source, p.SourceEpoch, p.SourceActor, p.Portal, p.Target, p.TargetEpoch, p.Authority.HostID,
		p.Authority.Incarnation, p.Session, p.Generation, p.ReservationEnd)
	return err
}

// CommitPassage moves the unique durable seat and completes its exact receipt
// in the same transaction. The room caller must have already retired its
// source actor and kept the destination ticket private.
func (r Seats) CommitPassage(ctx context.Context, p Passage) error {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := lockPassageAuthority(ctx, tx, p, true); err != nil {
		return err
	}
	var room string
	err = tx.QueryRowContext(ctx, `SELECT room_id FROM hosted_seats WHERE character_id = $1
		AND access_generation = $2 FOR UPDATE`, p.Character, p.Generation).Scan(&room)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	var committed bool
	err = tx.QueryRowContext(ctx, `SELECT committed_at IS NOT NULL FROM room_passages
		WHERE character_id = $1 AND request_key = $2 AND source_room = $3 AND source_epoch = $4
		AND source_actor = $5 AND portal_key = $6 AND target_room = $7 AND target_epoch = $8
		AND host_id = $9 AND host_incarnation = $10 AND session_id = $11 AND access_generation = $12
		AND reservation_expires = $13 AND reservation_expires > clock_timestamp() FOR UPDATE`,
		p.Character, p.Request, p.Source, p.SourceEpoch, p.SourceActor, p.Portal, p.Target, p.TargetEpoch,
		p.Authority.HostID, p.Authority.Incarnation, p.Session, p.Generation, p.ReservationEnd).Scan(&committed)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (committed && room != p.Target || !committed && room != p.Source) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if !committed {
		if p.WorldID != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE personal_world_memberships SET previous_room_id = room_id, room_id = $1, updated_at = statement_timestamp()
				WHERE character_id = $2`, p.Target, p.Character); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE hosted_seats SET room_id = $1, access_session_id = $3,
			takeover_resume_hash = CASE WHEN $4 THEN takeover_resume_hash END WHERE character_id = $2`,
			p.Target, p.Character, p.Session, p.DeviceRebound); err != nil {
			return err
		}
		if p.SourceCheckpointTick != 0 {
			if err := directory.FencePassageCheckpointTx(ctx, tx, p.Source, p.SourceCheckpointTick); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE room_passages SET committed_at = statement_timestamp()
			WHERE character_id = $1 AND request_key = $2`, p.Character, p.Request); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func lockPassageAuthority(ctx context.Context, tx *sql.Tx, p Passage, committing bool) (string, error) {
	var host, mode string
	err := tx.QueryRowContext(ctx, `SELECT id FROM room_hosts WHERE id = $1 AND incarnation = $2
		AND lease_until > clock_timestamp() FOR SHARE`, p.Authority.HostID, p.Authority.Incarnation).Scan(&host)
	if errors.Is(err, sql.ErrNoRows) {
		return "", directory.ErrUnavailable
	}
	if err != nil {
		return "", err
	}
	roomLock := ` FOR SHARE OF src, dest`
	if committing && p.SourceCheckpointTick != 0 {
		roomLock = ` FOR NO KEY UPDATE OF src FOR SHARE OF dest`
	}
	err = tx.QueryRowContext(ctx, `SELECT dest.mode_key FROM hosted_rooms src JOIN hosted_rooms dest ON dest.id = $3
		WHERE src.host_id = $1 AND dest.host_id = $1 AND src.id = $2 AND src.recovery_ready AND dest.recovery_ready
		AND (
			NOT $5 AND (src.parent_room_id = dest.id OR dest.parent_room_id = src.id
				OR $4 <> '' AND src.id <> dest.id AND src.parent_room_id = dest.parent_room_id)
			AND (NOT EXISTS (SELECT 1 FROM world_states w WHERE w.id IN (src.world_id, dest.world_id) AND w.personal)
				AND $4 = '' OR $4 <> '' AND src.world_id = $4 AND dest.world_id = $4
				AND EXISTS (SELECT 1 FROM world_states w WHERE w.id = $4 AND w.personal))
			OR $5 AND $4 <> '' AND src.owner_id=dest.owner_id
				AND EXISTS (SELECT 1 FROM world_states w WHERE w.id=$4 AND w.personal AND w.retired_at IS NULL)
				AND (src.world_id=$4 AND dest.world_id IS NULL AND dest.unlisted AND dest.parent_room_id=src.id
					OR dest.world_id=$4 AND src.world_id IS NULL AND src.unlisted AND EXISTS (
						SELECT 1 FROM hosted_rooms entry WHERE entry.id=src.parent_room_id
						AND entry.host_id=$1 AND entry.world_id=$4 AND entry.owner_id=dest.owner_id
						AND entry.recovery_ready))
		)`+roomLock, host, p.Source, p.Target, p.WorldID, p.LinkedActivity).Scan(&mode)
	if errors.Is(err, sql.ErrNoRows) {
		return "", directory.ErrUnavailable
	}
	if err != nil {
		return "", err
	}
	var generation int64
	err = tx.QueryRowContext(ctx, `SELECT a.room_access_generation FROM accounts a JOIN characters c ON c.account_id = a.id
		WHERE a.id = $1 AND c.id = $2 AND a.deletion_requested_at IS NULL
		AND (a.banned_until IS NULL OR a.banned_until <= clock_timestamp()) FOR SHARE OF a, c`, p.Account, p.Character).Scan(&generation)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (generation != p.Generation || p.Session == "") {
		return "", ErrForbidden
	}
	if err != nil {
		return "", err
	}
	if err := directory.LockSessionAccessTx(ctx, tx, p.Account, p.Session); err != nil {
		return "", err
	}
	if p.WorldID != "" {
		var room string
		err := tx.QueryRowContext(ctx, `SELECT room_id FROM personal_world_memberships
			WHERE character_id = $1 AND world_id = $2 AND session_id = $3 AND token <> ''
			AND room_id IN ($4, $5) AND host_id = $6 AND host_incarnation = $7
			AND (NOT $8 OR EXISTS (SELECT 1 FROM authorized_personal_world_memberships approved
				WHERE approved.character_id=$1 AND approved.world_id=$2 AND approved.session_id=$3))
			FOR UPDATE`,
			p.Character, p.WorldID, p.Session, p.Source, p.Target, host, p.Authority.Incarnation, p.LinkedActivity).Scan(&room)
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrForbidden
		}
		if err != nil {
			return "", err
		}
	}
	return mode, nil
}

func (r Seats) PrunePassages(ctx context.Context) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM room_passages WHERE (character_id, request_key) IN (
		SELECT character_id, request_key FROM room_passages WHERE retained_until <= statement_timestamp()
		ORDER BY retained_until LIMIT 128 FOR UPDATE SKIP LOCKED)`)
	return err
}
