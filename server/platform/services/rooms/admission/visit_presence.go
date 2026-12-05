package admission

import (
	"context"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/presence"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

var ErrWorldOwnerOffline = errors.New("the world owner is offline")

func RequireOnlineOwner(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, owner string) error {
	online, err := presence.Playing(ctx, db, owner)
	if err == nil && !online {
		return ErrWorldOwnerOffline
	}
	return err
}

const ownerVisitSeat = `SELECT 1 FROM authorized_personal_world_memberships owner
	JOIN characters c ON c.id=owner.character_id AND c.account_id=w.owner_id
	JOIN auth_sessions a ON a.id=owner.session_id AND a.account_id=c.account_id
	WHERE owner.world_id=w.id AND owner.entered_at IS NOT NULL
	AND a.scope='game' AND a.revoked_at IS NULL AND NOT a.room_access_revoked AND a.refresh_expires>statement_timestamp()
	AND (owner.recover_until>statement_timestamp() OR EXISTS (
		SELECT 1 FROM hosted_seats s JOIN hosted_rooms r ON r.id=s.room_id JOIN room_hosts h ON h.id=r.host_id
		WHERE s.character_id=owner.character_id AND s.room_id=owner.room_id AND s.access_session_id=owner.session_id
		AND owner.entered_room=s.room_id AND h.incarnation=owner.host_incarnation
		AND h.lease_until+` + directory.PersonalVisitRecoveryGrace + `>statement_timestamp()))`

const ownerInGame = `SELECT 1 FROM online_game_presence p WHERE p.account_id=w.owner_id AND p.in_game`

func RequireOwnerForContinuingVisit(ctx context.Context, db *sql.DB, world, owner string) error {
	var active bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (`+ownerInGame+`)
		OR EXISTS (`+ownerVisitSeat+`) FROM world_states w WHERE w.id=$1 AND w.owner_id=$2`, world, owner).Scan(&active)
	if err == nil && !active {
		return ErrWorldOwnerOffline
	}
	return err
}

// EndVisitsWithOfflineOwnerTx checks only the rooms currently watched by this
// host. The membership write and the wakeup for the seat's host commit together.
func EndVisitsWithOfflineOwnerTx(ctx context.Context, tx *sql.Tx, rooms []string, host, incarnation string) error {
	rows, err := tx.QueryContext(ctx, `UPDATE personal_world_memberships m
		SET token='',ended_by_owner_offline=TRUE,updated_at=statement_timestamp()
		FROM world_states w, characters c
		WHERE m.room_id=ANY($1::varchar[]) AND m.host_id=$2 AND m.host_incarnation=$3
		AND m.world_id=w.id AND c.id=m.character_id AND c.account_id<>w.owner_id AND m.token<>''
		AND NOT EXISTS (`+ownerInGame+`)
		AND NOT EXISTS (`+ownerVisitSeat+`)
		AND ($3='' OR EXISTS (SELECT 1 FROM room_hosts h
			WHERE h.id=$2 AND h.incarnation=$3 AND h.lease_until>clock_timestamp()))
		RETURNING m.room_id,m.character_id,c.account_id`, rooms, host, incarnation)
	if err != nil {
		return err
	}
	_, err = publishVisitDepartures(ctx, tx, rows)
	return err
}

// CheckVisitEnded confirms why a previously held seat can no longer recover.
func CheckVisitEnded(ctx context.Context, db *sql.DB, world, room, character, session string) error {
	var offline bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM personal_world_memberships
		WHERE world_id=$1 AND (room_id=$2 OR previous_room_id=$2)
		AND character_id=$3 AND session_id=$4 AND token='' AND ended_by_owner_offline)`,
		world, room, character, session).Scan(&offline)
	if err == nil && offline {
		return ErrWorldOwnerOffline
	}
	return err
}
