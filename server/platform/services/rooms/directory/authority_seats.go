package directory

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func LockSeatHostsTx(ctx context.Context, tx *sql.Tx, host string, characters []string) ([]string, error) {
	return lockHosts(ctx, tx, `SELECT h.id FROM room_hosts h
		WHERE h.id = $1 OR h.id IN (SELECT r.host_id FROM hosted_seats s JOIN hosted_rooms r ON s.room_id = r.id
			WHERE s.character_id = ANY($2)) ORDER BY h.id FOR SHARE`, host, characters)
}

func LockSeatRoomTx(ctx context.Context, tx *sql.Tx, room, host, incarnation string) (mode string, checkpointEnabled bool, err error) {
	err = tx.QueryRowContext(ctx, `SELECT r.mode_key, r.checkpoint_enabled`+liveRoom+
		` AND r.id = $1 AND h.id = $2 AND h.incarnation = $3 AND EXISTS (
			SELECT 1 FROM accounts a WHERE a.id = r.owner_id AND a.deletion_requested_at IS NULL) FOR SHARE OF r`,
		room, host, incarnation).Scan(&mode, &checkpointEnabled)
	if isMissing(err) {
		err = ErrUnavailable
	}
	return mode, checkpointEnabled, err
}

// MoveExpiredSeatTx protects a retained room from losing a seat while the
// original host is down. lockedHosts comes from LockSeatHostsTx.
func MoveExpiredSeatTx(ctx context.Context, tx *sql.Tx, room, character string, lockedHosts []string, generation int64, session string) (bool, error) {
	result, err := tx.ExecContext(ctx, `UPDATE hosted_seats s SET room_id = $1, access_generation = $4, access_session_id = NULLIF($5, ''),
		takeover_resume_hash = NULL
		FROM hosted_rooms r JOIN room_hosts h ON h.id = r.host_id
		WHERE s.character_id = $2 AND s.room_id = r.id AND h.id = ANY($3)
		AND h.lease_until <= clock_timestamp() AND NOT `+roomRetainsCheckpoint, room, character, lockedHosts, generation, session)
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	return changed == 1, err
}

type SeatLocation struct {
	State      string `json:"state"`
	Generation string `json:"authority_generation,omitempty"`
	Node       *Node  `json:"node,omitempty"`
}

// LocateSeat resolves a seat for a live login. The endpoint is hidden while
// a replacement stages a recovered room.
func (r Repository) LocateSeat(ctx context.Context, room, character, account, session string, checkpointLagSeconds int64) (SeatLocation, error) {
	var ready, pending bool
	var generation string
	var node Node
	err := r.db.QueryRowContext(ctx, `SELECT r.recovery_ready AND h.lease_until > statement_timestamp(),
		EXISTS (SELECT 1 FROM hosted_room_checkpoints cp WHERE cp.room_id = r.id
			AND cp.holder_incarnation = h.incarnation AND cp.tick >= r.checkpoint_min_tick AND cp.recover_until > statement_timestamp()
			AND (NOT r.recovery_ready OR cp.recover_until >= h.lease_until + $5 * INTERVAL '1 second')
			AND `+checkpointWorldBoundary+`
			AND NOT EXISTS (SELECT 1 FROM room_reward_results result WHERE result.room_id = r.id
				AND result.room_epoch = cp.room_epoch AND result.tick > cp.tick)),
		h.incarnation, h.id, h.role, h.api_origin, h.udp_endpoint, h.direct_ip, h.udp_identity
		FROM hosted_seats s JOIN hosted_rooms r ON r.id = s.room_id JOIN room_hosts h ON h.id = r.host_id
		JOIN characters c ON c.id = s.character_id JOIN accounts a ON a.id = c.account_id
		JOIN auth_sessions caller ON caller.id = $4 AND caller.account_id = a.id AND caller.scope = 'game'
		WHERE r.id = $1 AND c.id = $2 AND a.id = $3 AND a.room_access_generation = s.access_generation
		AND a.deletion_requested_at IS NULL AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())
		AND caller.revoked_at IS NULL AND NOT caller.room_access_revoked AND caller.access_expires > statement_timestamp()
		AND (s.access_session_id IS NULL OR s.access_session_id = caller.id)
		AND (r.world_id IS NULL OR NOT r.checkpoint_enabled OR `+personalCheckpointSeat+`)`, room, character, account, session, checkpointLagSeconds).
		Scan(&ready, &pending, &generation, &node.ID, &node.Role, &node.API, &node.UDP, &node.DirectIP, &node.UDPIdentity)
	if isMissing(err) {
		return SeatLocation{}, ErrNotFound
	}
	if err != nil {
		return SeatLocation{}, err
	}
	if ready {
		return SeatLocation{State: "ready", Generation: generation, Node: &node}, nil
	}
	if pending {
		return SeatLocation{State: "recovering"}, nil
	}
	return SeatLocation{}, ErrNotFound
}

// RecoveryResumeAllowed verifies the original seat after the replacement
// publishes. The room has already authenticated the restored resume token.
func (r Repository) RecoveryResumeAllowed(ctx context.Context, room, character, host, incarnation string) (bool, error) {
	var allowed bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM hosted_seats s JOIN hosted_rooms r ON r.id = s.room_id JOIN room_hosts h ON h.id = r.host_id
		JOIN characters c ON c.id = s.character_id JOIN accounts a ON a.id = c.account_id
		LEFT JOIN auth_sessions login ON login.id = s.access_session_id AND login.account_id = a.id AND login.scope = 'game'
		WHERE r.id = $1 AND c.id = $2 AND h.id = $3 AND h.incarnation = $4 AND r.recovery_ready
		AND h.lease_until > statement_timestamp() AND a.room_access_generation = s.access_generation
		AND a.deletion_requested_at IS NULL AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())
		AND (s.access_session_id IS NULL OR login.id IS NOT NULL AND login.revoked_at IS NULL AND NOT login.room_access_revoked)
		AND (r.world_id IS NULL OR `+personalCheckpointSeat+`)
	)`, room, character, host, incarnation).Scan(&allowed)
	return allowed, err
}

type PersonalVisit struct {
	World, Token, Room, Map string
}

// PersonalVisitRecoveryGrace is the PostgreSQL interval shared by seat
// recovery and the admission check for a visit retained by a lost host.
const PersonalVisitRecoveryGrace = `INTERVAL '75 seconds'`

const guestHostRecoveryOpen = `(COALESCE(m.recover_until>statement_timestamp(),FALSE) OR EXISTS (
	SELECT 1 FROM room_hosts h WHERE h.id=m.host_id AND h.incarnation=m.host_incarnation
	AND h.lease_until+` + PersonalVisitRecoveryGrace + `>statement_timestamp()))`

// ReadPersonalVisitForRecovery looks up a bound visit even when a different
// survivor already opened the world and the old directory seats are gone.
func (r Repository) ReadPersonalVisitForRecovery(ctx context.Context, world, character, session, oldRoom string) (PersonalVisit, error) {
	var visit PersonalVisit
	err := r.db.QueryRowContext(ctx, `SELECT m.world_id,m.token,m.room_id,m.visit_map FROM authorized_personal_world_memberships m
		WHERE m.character_id=$1 AND m.world_id=$2 AND m.session_id=$3
		AND (m.room_id=$4 OR m.previous_room_id=$4) AND m.room_id<>'' AND m.token<>''
		AND (NOT m.temporary_visit OR `+guestHostRecoveryOpen+`)`, character, world, session, oldRoom).
		Scan(&visit.World, &visit.Token, &visit.Room, &visit.Map)
	if isMissing(err) {
		return PersonalVisit{}, ErrNotFound
	}
	return visit, err
}

// EndExpiredVisits clears visits whose departed host can no longer
// hand off their seat. This also releases any data held for that visit.
func (r Repository) EndExpiredVisits(ctx context.Context) error {
	_, err := r.db.ExecContext(ctx, `WITH ended AS (
		SELECT m.character_id FROM personal_world_memberships m
		WHERE m.temporary_visit AND m.token<>'' AND m.room_id<>'' AND m.host_incarnation<>''
		AND NOT `+guestHostRecoveryOpen+` ORDER BY m.host_id,m.host_incarnation,m.character_id
		LIMIT 128 FOR UPDATE OF m SKIP LOCKED
	) UPDATE personal_world_memberships m SET token='',updated_at=statement_timestamp()
	FROM ended e WHERE m.character_id=e.character_id`)
	return err
}

// EndInterruptedLocalVisits runs when the standalone host starts. Its
// predecessor's in-memory rooms cannot hold any resumable seats.
func (r Repository) EndInterruptedLocalVisits(ctx context.Context, host string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE personal_world_memberships SET token='',updated_at=statement_timestamp()
		WHERE host_id=$1 AND host_incarnation='' AND temporary_visit AND token<>''`, host)
	return err
}

// HasWorldGuestsTx checks the default visitor scope, including reservations
// and reconnecting guests. Independently managed maps keep their own seats.
func HasWorldGuestsTx(ctx context.Context, tx *sql.Tx, world, owner string) (bool, error) {
	var occupied bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM hosted_seats s JOIN hosted_rooms r ON r.id=s.room_id
		JOIN room_hosts h ON h.id=r.host_id JOIN characters c ON c.id=s.character_id
		JOIN personal_world_memberships m ON m.character_id=c.id AND m.world_id=r.world_id AND m.token<>'' AND m.visit_map=''
		WHERE r.world_id=$1 AND c.account_id<>$2 AND (h.lease_until>clock_timestamp() OR `+roomRetainsCheckpoint+`))`,
		world, owner).Scan(&occupied)
	return occupied, err
}

// BeginPersonalVisit pins the visit to a durable seat while that authority
// is live or recoverable.
func (r Repository) BeginPersonalVisit(ctx context.Context, world, character, session, token, mapKey string,
	checkVisitor func(context.Context, *sql.Tx, string, string, worlds.VisitPolicy) error) (PersonalVisit, error) {
	if checkVisitor == nil {
		return PersonalVisit{}, ErrInvalid
	}
	var visit PersonalVisit
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return PersonalVisit{}, err
	}
	defer tx.Rollback()
	var owner, account string
	var policy worlds.VisitPolicy
	var permanent, open bool
	err = tx.QueryRowContext(ctx, `SELECT w.owner_id,c.account_id,w.visit_policy,w.visits_open,w.owner_id=c.account_id OR $3='' AND EXISTS (
			SELECT 1 FROM personal_world_visitors v WHERE v.world_id=w.id AND v.account_id=c.account_id)
		FROM world_states w JOIN characters c ON c.id=$2
		WHERE w.id=$1 AND w.personal AND w.retired_at IS NULL AND (w.owner_id=c.account_id OR NOT w.temporary)
		FOR UPDATE OF w`, world, character, mapKey).Scan(&owner, &account, &policy, &open, &permanent)
	if isMissing(err) {
		return PersonalVisit{}, ErrForbidden
	}
	if err != nil {
		return PersonalVisit{}, err
	}
	if owner == account {
		mapKey = ""
	} else if mapKey != "" {
		scoped, err := worlds.ReadMapVisitPolicy(ctx, tx, world, mapKey)
		if err != nil {
			return PersonalVisit{}, err
		}
		policy, open = scoped, scoped != worlds.VisitsClosed
	}
	if owner != account && !open {
		return PersonalVisit{}, ErrForbidden
	}
	if owner != account && (!permanent || policy.RequiresFriendship()) {
		if !permanent && session == "" {
			return PersonalVisit{}, ErrUnauthorized
		}
		if err := LockSessionAccessTx(ctx, tx, account, session); err != nil {
			return PersonalVisit{}, err
		}
		if err := checkVisitor(ctx, tx, owner, account, policy); err != nil {
			return PersonalVisit{}, err
		}
	}
	var approval sql.NullTime
	direct := !permanent && policy == worlds.FriendsMayVisit
	if !permanent {
		err = tx.QueryRowContext(ctx, `SELECT m.world_id,m.token,m.room_id,m.visit_map FROM authorized_personal_world_memberships m
			WHERE m.character_id=$1 AND m.world_id=$2 AND m.session_id=$3 AND m.visit_map=$4
			AND (m.room_id='' OR (m.entered_room<>m.room_id AND m.visit_approved_until>statement_timestamp()) OR
			(m.room_id<>'' AND (m.host_incarnation='' OR EXISTS (SELECT 1 FROM hosted_seats s
				JOIN hosted_rooms r ON r.id=s.room_id JOIN room_hosts h ON h.id=r.host_id
				WHERE s.character_id=m.character_id AND s.room_id=m.room_id AND s.access_session_id=m.session_id
				AND (h.lease_until>clock_timestamp() OR `+roomRetainsCheckpoint+`)))))`, character, world, session, mapKey).
			Scan(&visit.World, &visit.Token, &visit.Room, &visit.Map)
		if !isMissing(err) {
			if err != nil {
				return PersonalVisit{}, err
			}
			return visit, tx.Commit()
		}
		if !direct {
			err = tx.QueryRowContext(ctx, `DELETE FROM personal_world_visit_requests
				WHERE world_id=$1 AND account_id=$2 AND map_key=$3 AND approved_until>statement_timestamp() RETURNING approved_until`,
				world, account, mapKey).Scan(&approval)
			if isMissing(err) {
				return PersonalVisit{}, ErrForbidden
			}
			if err != nil {
				return PersonalVisit{}, err
			}
		}
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO personal_world_memberships
		(character_id,world_id,session_id,token,visit_approved_until,visit_map,direct_visit) VALUES($1,$2,$3,$4,$5,$6,$7)
		ON CONFLICT(character_id) DO UPDATE SET
		world_id=EXCLUDED.world_id, session_id=EXCLUDED.session_id,visit_approved_until=EXCLUDED.visit_approved_until,visit_map=EXCLUDED.visit_map,
		direct_visit=EXCLUDED.direct_visit,
		entered_at=CASE WHEN personal_world_memberships.world_id=$2 AND personal_world_memberships.session_id=$3
			AND personal_world_memberships.visit_map=$6 AND personal_world_memberships.token<>'' AND $8
			THEN personal_world_memberships.entered_at END,
		entered_room=CASE WHEN personal_world_memberships.world_id=$2 AND personal_world_memberships.session_id=$3
			AND personal_world_memberships.visit_map=$6 AND personal_world_memberships.token<>'' AND $8
			THEN personal_world_memberships.entered_room ELSE '' END,
		entered_mode=CASE WHEN personal_world_memberships.world_id=$2 AND personal_world_memberships.session_id=$3
			AND personal_world_memberships.visit_map=$6 AND personal_world_memberships.token<>'' AND $8
			THEN personal_world_memberships.entered_mode ELSE '' END,
		token=CASE WHEN $8 AND personal_world_memberships.world_id=$2 AND personal_world_memberships.session_id=$3 AND personal_world_memberships.token<>''
			THEN personal_world_memberships.token ELSE EXCLUDED.token END,
		room_id=CASE WHEN $8 AND personal_world_memberships.world_id=$2 AND personal_world_memberships.session_id=$3
			THEN personal_world_memberships.room_id ELSE '' END,
		previous_room_id=CASE WHEN $8 AND personal_world_memberships.world_id=$2 AND personal_world_memberships.session_id=$3
			THEN personal_world_memberships.previous_room_id ELSE '' END,
		host_id=CASE WHEN $8 AND personal_world_memberships.world_id=$2 AND personal_world_memberships.session_id=$3
			THEN personal_world_memberships.host_id ELSE '' END,
		host_incarnation=CASE WHEN $8 AND personal_world_memberships.world_id=$2 AND personal_world_memberships.session_id=$3
			THEN personal_world_memberships.host_incarnation ELSE '' END,
		recover_until=NULL,
		ended_by_owner_offline=FALSE,
		updated_at=statement_timestamp()
		WHERE (personal_world_memberships.world_id, personal_world_memberships.session_id,personal_world_memberships.visit_map) = ($2,$3,$6)
		OR NOT EXISTS (SELECT 1 FROM hosted_seats s JOIN hosted_rooms r ON r.id=s.room_id
			JOIN room_hosts h ON h.id=r.host_id
			WHERE s.character_id=$1 AND (h.lease_until > clock_timestamp() OR `+roomRetainsCheckpoint+`))
		RETURNING world_id, token, room_id, visit_map`, character, world, session, token, approval, mapKey, direct, permanent).
		Scan(&visit.World, &visit.Token, &visit.Room, &visit.Map)
	if isMissing(err) {
		return PersonalVisit{}, ErrConflict
	}
	if err != nil {
		return PersonalVisit{}, err
	}
	return visit, tx.Commit()
}

// LockSessionAccessTx checks a bound game login in the caller's seat
// transaction. A party grant without a login binding needs no session lock.
func LockSessionAccessTx(ctx context.Context, tx *sql.Tx, owner, session string) error {
	if session == "" {
		return nil
	}
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM auth_sessions WHERE id = $1 AND account_id = $2 AND scope = 'game'
		AND revoked_at IS NULL AND NOT room_access_revoked FOR SHARE`, session, owner).Scan(&id)
	if isMissing(err) {
		return ErrUnauthorized
	}
	return err
}

// ReleaseSeatAtCheckpointBoundary removes a seat and fences the preceding
// checkpoints atomically under the live room's authority.
func (r Repository) ReleaseSeatAtCheckpointBoundary(ctx context.Context, host, incarnation, room, character string, firstValidTick uint64) error {
	var active bool
	err := r.db.QueryRowContext(ctx, `WITH live_host AS MATERIALIZED (
		SELECT id FROM room_hosts WHERE id = $2 AND incarnation = $3 AND lease_until > clock_timestamp() FOR SHARE
	), authority AS MATERIALIZED (
		SELECT r.id FROM live_host h JOIN hosted_rooms r ON r.host_id = h.id
		WHERE r.id = $1 AND r.recovery_ready FOR UPDATE OF r
	), released AS (
		DELETE FROM hosted_seats s USING authority a WHERE s.room_id = a.id AND s.character_id = $4 RETURNING s.room_id,s.character_id
	), cleared_visit AS (
		UPDATE personal_world_memberships m SET token='',updated_at=statement_timestamp()
		FROM released s WHERE m.room_id=s.room_id AND m.character_id=s.character_id AND m.temporary_visit
	), fenced AS (
		UPDATE hosted_rooms r SET checkpoint_min_tick = GREATEST(r.checkpoint_min_tick, $5)
		FROM released s WHERE r.id = s.room_id AND r.checkpoint_enabled
	) SELECT EXISTS (SELECT 1 FROM authority)`,
		room, host, incarnation, character, firstValidTick).Scan(&active)
	if err == nil && !active {
		return ErrUnavailable
	}
	return err
}
