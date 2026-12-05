package admission

import (
	"context"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/accesschanges"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

type VisitDeparture struct{ Room, Character string }

type PersonalSeatReservation struct {
	World, Map, Token, PreviousRoom, OnlineOwner string
	Room, Character, Session                     string
	Authority                                    HostAuthority
}

// RecordPersonalReservationTx binds the authorized visit to its seat. Hold the
// world across this check and the seat claim so a world rule can close guest
// admission without racing a new reservation.
func RecordPersonalReservationTx(ctx context.Context, tx *sql.Tx, p PersonalSeatReservation) error {
	var world string
	err := tx.QueryRowContext(ctx, `SELECT id FROM world_states WHERE id=$1 AND personal AND retired_at IS NULL FOR SHARE`, p.World).Scan(&world)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrForbidden
	}
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE personal_world_memberships m SET
		previous_room_id=CASE WHEN $5<>'' THEN $5 WHEN m.room_id<>$4 THEN '' ELSE m.previous_room_id END,
		room_id=$4,host_id=$6,host_incarnation=$7,
		recover_until=CASE WHEN $5<>'' THEN m.recover_until END,updated_at=statement_timestamp()
		WHERE m.character_id=$1 AND m.world_id=$2 AND m.token=$3 AND m.session_id=$8
		AND m.visit_map=$9 AND ($5='' OR m.room_id=$5 OR m.previous_room_id=$5)
		AND EXISTS (SELECT 1 FROM authorized_personal_world_memberships v WHERE v.character_id=m.character_id)
		AND ($10='' OR EXISTS (SELECT 1 FROM online_game_presence p WHERE p.account_id=$10 AND p.in_game))`,
		p.Character, p.World, p.Token, p.Room, p.PreviousRoom, p.Authority.HostID, p.Authority.Incarnation,
		p.Session, p.Map, p.OnlineOwner)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil || count == 1 {
		return err
	}
	if p.OnlineOwner != "" {
		if err := RequireOnlineOwner(ctx, tx, p.OnlineOwner); err != nil {
			return err
		}
	}
	return ErrForbidden
}

// MarkVisitEnteredTx distinguishes a mounted actor from an unused reservation.
func MarkVisitEnteredTx(ctx context.Context, tx *sql.Tx, world, room, character, mode string) error {
	_, err := tx.ExecContext(ctx, `UPDATE personal_world_memberships SET entered_at=COALESCE(entered_at,statement_timestamp()),
		entered_room=$2,entered_mode=$4,recover_until=NULL
		WHERE world_id=$1 AND room_id=$2 AND character_id=$3 AND entered_room<>$2 AND token<>''`, world, room, character, mode)
	return err
}

type WorldSeat struct {
	World, Room, Mode, Owner, Token string
}

func ReadEnteredVisitSeatTx(ctx context.Context, tx *sql.Tx, account, character, session string) (WorldSeat, error) {
	var seat WorldSeat
	err := tx.QueryRowContext(ctx, `SELECT m.world_id,m.room_id,m.entered_mode,w.owner_id,m.token
		FROM personal_world_memberships m JOIN characters c ON c.id=m.character_id JOIN world_states w ON w.id=m.world_id
		WHERE c.account_id=$1 AND c.id=$2 AND m.session_id=$3 AND m.room_id<>'' AND m.entered_room=m.room_id
		AND NOT w.temporary AND EXISTS (SELECT 1 FROM authorized_personal_world_memberships a WHERE a.character_id=m.character_id)
		AND (m.host_incarnation='' OR EXISTS (SELECT 1 FROM hosted_seats s JOIN hosted_rooms r ON r.id=s.room_id
			JOIN room_hosts h ON h.id=r.host_id WHERE s.character_id=m.character_id AND s.room_id=m.room_id
			AND s.access_session_id=m.session_id AND h.lease_until>statement_timestamp())) FOR SHARE OF m`,
		account, character, session).Scan(&seat.World, &seat.Room, &seat.Mode, &seat.Owner, &seat.Token)
	return seat, err
}

// VisitReservationAuthorizedTx checks the exact personal membership used to
// issue a ticket. Approval rows can be consumed before the player arrives.
func VisitReservationAuthorizedTx(ctx context.Context, tx *sql.Tx, userAccount, world, room, character, session string) (bool, error) {
	var authorized bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM authorized_personal_world_memberships a
		WHERE a.character_id=m.character_id) FROM personal_world_memberships m JOIN characters c ON c.id=m.character_id
		WHERE c.account_id=$1 AND m.world_id=$2 AND m.room_id=$3 AND m.character_id=$4 AND m.session_id=$5
		AND (m.host_incarnation='' OR EXISTS (SELECT 1 FROM hosted_seats s JOIN hosted_rooms r ON r.id=s.room_id
			JOIN room_hosts h ON h.id=r.host_id WHERE s.character_id=m.character_id AND s.room_id=m.room_id
			AND s.access_session_id=m.session_id AND h.incarnation=m.host_incarnation AND h.lease_until>statement_timestamp())) FOR SHARE OF m`,
		userAccount, world, room, character, session).Scan(&authorized)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return authorized, err
}

// ReadEnteredCharacterVisitTx is for a trusted group coordinator checking an
// accepted member's current seat from another room host.
func ReadEnteredCharacterVisitTx(ctx context.Context, tx *sql.Tx, account, character string) (WorldSeat, error) {
	var session string
	if err := tx.QueryRowContext(ctx, `SELECT m.session_id FROM personal_world_memberships m
		JOIN characters c ON c.id=m.character_id WHERE c.id=$1 AND c.account_id=$2 AND m.token<>''`,
		character, account).Scan(&session); err != nil {
		return WorldSeat{}, err
	}
	return ReadEnteredVisitSeatTx(ctx, tx, account, character, session)
}

func CancelEnteredVisitSeatTx(ctx context.Context, tx *sql.Tx, seat WorldSeat, character, account, session string) (VisitDeparture, error) {
	var departure VisitDeparture
	err := tx.QueryRowContext(ctx, `UPDATE personal_world_memberships m SET token='',updated_at=statement_timestamp()
		FROM characters c WHERE m.character_id=$1 AND m.world_id=$2 AND m.room_id=$3 AND m.session_id=$4
		AND c.id=m.character_id AND c.account_id=$5 AND m.token IN ($6,'') RETURNING m.room_id,m.character_id`,
		character, seat.World, seat.Room, session, account, seat.Token).Scan(&departure.Room, &departure.Character)
	if err != nil {
		return departure, err
	}
	return departure, accesschanges.RecordTx(ctx, tx, account)
}

// ReauthorizeActivityVisitTx redeems a game's retained departure record. The
// caller proved entry into this world before relinquishing the original seat.
// A changed relationship or a closed world can still prevent normal return.
func ReauthorizeActivityVisitTx(ctx context.Context, tx *sql.Tx, source WorldSeat, character, account, session string) error {
	var owner string
	var allowed, direct bool
	var policy worlds.VisitPolicy
	err := tx.QueryRowContext(ctx, `SELECT w.owner_id,w.visits_open,w.visit_policy,m.direct_visit
		FROM world_states w JOIN personal_world_memberships m ON m.world_id=w.id
		JOIN characters c ON c.id=m.character_id AND c.account_id=$5
		WHERE w.id=$1 AND m.character_id=$2 AND m.session_id=$3 AND m.room_id=$4
		AND m.visit_map='' AND m.entered_at IS NOT NULL AND NOT m.ended_by_owner_offline
		FOR SHARE OF w,m`, source.World, character, session, source.Room, account).Scan(&owner, &allowed, &policy, &direct)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrForbidden
	}
	if err != nil {
		return err
	}
	if owner != source.Owner || !allowed {
		return ErrVisitsClosed
	}
	if err := RequireEligibleVisitor(ctx, tx, owner, account, policy); err != nil {
		return err
	}
	if policy == worlds.FriendsMayVisit {
		return nil
	}
	if direct {
		// A direct visit cannot supply approval under a newly selected policy.
		return ErrForbidden
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO personal_world_visit_requests(world_id,account_id,map_key,applicant_session,approved_until)
		VALUES($1,$2,'',$3,statement_timestamp()+interval '30 seconds')
		ON CONFLICT(world_id,account_id,map_key) DO UPDATE
		SET approved_until=EXCLUDED.approved_until
		WHERE personal_world_visit_requests.applicant_session=EXCLUDED.applicant_session`, source.World, account, session)
	return err
}

// CancelVisitTx clears a player's visit and publishes the changed access.
func CancelVisitTx(ctx context.Context, tx *sql.Tx, world, character, account, session string) (VisitDeparture, error) {
	var departure VisitDeparture
	err := tx.QueryRowContext(ctx, `UPDATE personal_world_memberships m SET token='',updated_at=statement_timestamp()
		FROM characters c WHERE m.character_id=$1 AND m.world_id=$2 AND m.session_id=$3 AND c.id=m.character_id AND c.account_id=$4
		RETURNING m.room_id,m.character_id`, character, world, session, account).Scan(&departure.Room, &departure.Character)
	if errors.Is(err, sql.ErrNoRows) {
		return VisitDeparture{}, nil
	}
	if err != nil {
		return VisitDeparture{}, err
	}
	return departure, accesschanges.RecordTx(ctx, tx, account)
}

// SetVisitorTx updates one owner's world access list. A nil edit revokes access
// and cancels active visits before the hosts see the new revision.
func SetVisitorTx(ctx context.Context, tx *sql.Tx, world, owner, visitor string, edit *bool) ([]VisitDeparture, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM world_states
		WHERE id=$1 AND owner_id=$2 AND personal AND NOT temporary AND retired_at IS NULL FOR UPDATE`, world, owner).Scan(&id)
	if err != nil {
		return nil, err
	}
	if edit != nil {
		if err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id=$1 AND deletion_requested_at IS NULL`, visitor).Scan(&id); err != nil {
			return nil, err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO personal_world_visitors(world_id,account_id,can_edit)
			VALUES($1,$2,$3) ON CONFLICT(world_id,account_id) DO UPDATE SET can_edit=EXCLUDED.can_edit`, world, visitor, *edit)
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM personal_world_visitors WHERE world_id=$1 AND account_id=$2`, world, visitor); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `UPDATE personal_world_memberships m SET token='',updated_at=statement_timestamp()
		FROM characters c WHERE m.world_id=$1 AND c.id=m.character_id AND c.account_id=$2
		RETURNING m.room_id,m.character_id`, world, visitor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var departures []VisitDeparture
	for rows.Next() {
		var departure VisitDeparture
		if err := rows.Scan(&departure.Room, &departure.Character); err != nil {
			return nil, err
		}
		departures = append(departures, departure)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return departures, accesschanges.RecordTx(ctx, tx, visitor)
}
