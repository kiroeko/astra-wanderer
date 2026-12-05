package scene

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

type VisitOrigin struct {
	Landing
	World string `json:"world"`
}

type VisitMove struct {
	ID, Account, Session, Character, World string
	RedirectedFrom                         string
	Source                                 admission.WorldSeat
	Target                                 Landing
	Returning, Released, Arrived           bool
	Grant                                  *admission.Grant
}

const worldVisitMoveFields = `id,account_id,session_id,character_id,target_world,COALESCE(redirected_from,''),source,target,own_return,released,arrived,grant_data`

func scanWorldVisitMove(row interface{ Scan(...any) error }) (VisitMove, error) {
	var move VisitMove
	var source, target, grant []byte
	err := row.Scan(&move.ID, &move.Account, &move.Session, &move.Character, &move.World, &move.RedirectedFrom, &source, &target,
		&move.Returning, &move.Released, &move.Arrived, &grant)
	if err != nil {
		return move, err
	}
	err = errors.Join(json.Unmarshal(source, &move.Source), json.Unmarshal(target, &move.Target))
	if err == nil && len(grant) != 0 {
		err = json.Unmarshal(grant, &move.Grant)
	}
	return move, err
}

func RecentVisit(ctx context.Context, db worlds.StateReader, user identity.Identity) (VisitMove, error) {
	return scanWorldVisitMove(db.QueryRowContext(ctx, `SELECT `+worldVisitMoveFields+` FROM player_world_visit_moves
		WHERE account_id=$1 AND session_id=$2 AND expires_at>statement_timestamp()`, user.ID, user.SessionID))
}

func StageVisitTx(ctx context.Context, tx *sql.Tx, move VisitMove) (VisitMove, error) {
	from, _ := json.Marshal(move.Source)
	to, _ := json.Marshal(move.Target)
	return scanWorldVisitMove(tx.QueryRowContext(ctx, `INSERT INTO player_world_visit_moves
		(account_id,id,session_id,character_id,source,target_world,target,own_return) VALUES($1,$2,$3,$4,$5::jsonb,$6,$7::jsonb,$8)
		ON CONFLICT (account_id) DO UPDATE SET id=EXCLUDED.id,session_id=EXCLUDED.session_id,character_id=EXCLUDED.character_id,
		source=EXCLUDED.source,target_world=EXCLUDED.target_world,target_room='',redirected_from=NULL,target=EXCLUDED.target,own_return=EXCLUDED.own_return,
		released=FALSE,arrived=FALSE,grant_data=NULL,next_attempt=EXCLUDED.next_attempt,expires_at=EXCLUDED.expires_at
		RETURNING `+worldVisitMoveFields, move.Account, rand.Text(), move.Session, move.Character, from, move.World, to, move.Returning))
}

func CurrentVisit(ctx context.Context, db worlds.StateReader, user identity.Identity) (VisitMove, error) {
	return scanWorldVisitMove(db.QueryRowContext(ctx, `SELECT `+worldVisitMoveFields+` FROM player_world_visit_moves
		WHERE account_id=$1 AND session_id=$2 AND (NOT arrived OR grant_data IS NOT NULL) AND expires_at>statement_timestamp()`, user.ID, user.SessionID))
}

func PendingVisitID(ctx context.Context, db worlds.StateReader, user identity.Identity) (string, error) {
	var move string
	err := db.QueryRowContext(ctx, `SELECT id FROM player_world_visit_moves WHERE account_id=$1
		AND session_id=$2 AND NOT arrived AND expires_at>clock_timestamp()`, user.ID, user.SessionID).Scan(&move)
	return move, err
}

func LeaseVisit(ctx context.Context, db *sql.DB, id, session string) (VisitMove, error) {
	return scanWorldVisitMove(db.QueryRowContext(ctx, `UPDATE player_world_visit_moves
		SET next_attempt=clock_timestamp()+interval '8 seconds' WHERE id=$1 AND next_attempt<=clock_timestamp()
		AND expires_at>clock_timestamp() AND grant_data IS NULL AND NOT arrived AND session_id=$2 RETURNING `+worldVisitMoveFields, id, session))
}

func ReplayVisitTicket(ctx context.Context, db *sql.DB, id, session string) (VisitMove, error) {
	return scanWorldVisitMove(db.QueryRowContext(ctx, `SELECT `+worldVisitMoveFields+` FROM player_world_visit_moves
			WHERE id=$1 AND grant_data IS NOT NULL AND expires_at>clock_timestamp() AND session_id=$2`, id, session))
}

func PublishVisitTicket(ctx context.Context, db *sql.DB, move VisitMove, grant admission.Grant) error {
	raw, _ := json.Marshal(grant)
	_, err := postgres.InTx(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		result, err := tx.ExecContext(ctx, `UPDATE player_world_visit_moves SET grant_data=$2::jsonb,expires_at=$3,target_room=$5
			WHERE id=$1 AND session_id=$4 AND grant_data IS NULL`, move.ID, raw, grant.ExpiresAt, move.Session, grant.Room.ID)
		if err := postgres.ChangedRevision(result, err); err != nil {
			return struct{}{}, err
		}
		key := "world-visit/" + move.ID
		if move.RedirectedFrom != "" {
			key += "/return"
		}
		return struct{}{}, inbox.NotifyTx(ctx, tx, move.Account, key, "world_visit_ready",
			map[string]string{"world_id": move.World, "room_id": grant.Room.ID})
	})
	return err
}

func DiscardUnreleasedVisit(ctx context.Context, db *sql.DB, move VisitMove) error {
	_, err := db.ExecContext(ctx, `DELETE FROM player_world_visit_moves
		WHERE id=$1 AND session_id=$2 AND NOT released AND grant_data IS NULL`, move.ID, move.Session)
	return err
}

func RedirectReleasedVisitTx(ctx context.Context, tx *sql.Tx, move VisitMove, session, world string, landing Landing) (VisitMove, error) {
	raw, _ := json.Marshal(landing)
	return scanWorldVisitMove(tx.QueryRowContext(ctx, `UPDATE player_world_visit_moves
			SET redirected_from=target_world,target_world=$3,target_room='',target=$4::jsonb,own_return=TRUE,grant_data=NULL,
				next_attempt=CASE WHEN grant_data IS NOT NULL THEN clock_timestamp() ELSE next_attempt END,
				expires_at=clock_timestamp()+interval '90 seconds'
			WHERE id=$1 AND session_id=$2 AND released AND NOT arrived AND NOT own_return AND target_world=$5
			RETURNING `+worldVisitMoveFields, move.ID, session, world, raw, move.World))
}

func MarkVisitReleasedTx(ctx context.Context, tx *sql.Tx, move VisitMove) error {
	result, err := tx.ExecContext(ctx, `UPDATE player_world_visit_moves SET released=TRUE WHERE id=$1 AND session_id=$2`, move.ID, move.Session)
	return postgres.ChangedRevision(result, err)
}

type PendingVisit struct{ ID, Session string }

func DueVisits(ctx context.Context, db *sql.DB) ([]PendingVisit, error) {
	rows, err := db.QueryContext(ctx, `SELECT id,session_id FROM player_world_visit_moves WHERE grant_data IS NULL AND NOT arrived
		AND next_attempt<=clock_timestamp() AND expires_at>clock_timestamp() ORDER BY next_attempt LIMIT 16`)
	if err != nil {
		return nil, err
	}
	var pending []PendingVisit
	for rows.Next() {
		var move PendingVisit
		if rows.Scan(&move.ID, &move.Session) == nil {
			pending = append(pending, move)
		}
	}
	_ = rows.Close()
	return pending, nil
}

func VisitFromRoom(ctx context.Context, db worlds.StateReader, user identity.Identity, room, world string) (VisitMove, error) {
	const query = `SELECT ` + worldVisitMoveFields + ` FROM player_world_visit_moves WHERE account_id=$1 AND session_id=$2
		AND source->>'Room'=$3 AND target_world=$4 AND expires_at>statement_timestamp()`
	return scanWorldVisitMove(db.QueryRowContext(ctx, query, user.ID, user.SessionID, room, world))
}

func SetVisitTargetTx(ctx context.Context, tx *sql.Tx, move VisitMove) error {
	raw, _ := json.Marshal(move.Target)
	_, err := tx.ExecContext(ctx, `UPDATE player_world_visit_moves SET target=$2::jsonb WHERE id=$1`, move.ID, raw)
	return err
}
