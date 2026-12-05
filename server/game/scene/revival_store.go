package scene

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

type RevivalDestination struct {
	Mode     string                   `json:"mode"`
	Beacon   exploration.RevivalPoint `json:"beacon"`
	Accident string                   `json:"accident,omitempty"`
}

type RevivalPassage struct {
	Key, Source, Target, Character string
	User                           identity.Identity
	Destination                    RevivalDestination
}

var ErrRevivalPending = errors.New("the next revival ticket is pending")

func ReadRevivalGrant(ctx context.Context, db *sql.DB, user identity.Identity) (admission.Grant, error) {
	var data []byte
	var grant admission.Grant
	err := db.QueryRowContext(ctx, `SELECT grant_data,character_id,target_room FROM player_revival_passages
		WHERE account_id=$1 AND session_id=$2 AND (target_room<>'' OR grant_data IS NOT NULL) AND expires_at>clock_timestamp()
		ORDER BY expires_at DESC LIMIT 1`, user.ID, user.SessionID).Scan(&data, &grant.Character, &grant.Room.ID)
	if err == nil && data == nil {
		err = ErrRevivalPending
	} else if err == nil {
		err = json.Unmarshal(data, &grant)
	}
	return grant, err
}

func QueueRevival(ctx context.Context, db *sql.DB, host string, passage RevivalPassage) error {
	destination, err := json.Marshal(passage.Destination)
	if err != nil {
		return err
	}
	_, err = postgres.InTx(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		if err := identity.LockGameSession(ctx, tx, passage.User); err != nil {
			return struct{}{}, err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO player_revival_passages
			(request_key,account_id,character_id,session_id,host_id,source_room,destination,expires_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,clock_timestamp()+interval '2 minutes') ON CONFLICT (request_key) DO NOTHING`,
			passage.Key, passage.User.ID, passage.Character, passage.User.SessionID, host, passage.Source, destination)
		return struct{}{}, err
	})
	return err
}

func PendingRevivals(ctx context.Context, db *sql.DB, host string) ([]RevivalPassage, error) {
	rows, err := db.QueryContext(ctx, `SELECT request_key,account_id,character_id,session_id,source_room,target_room,destination
		FROM player_revival_passages WHERE host_id=$1 AND grant_data IS NULL AND expires_at>clock_timestamp()
		ORDER BY expires_at LIMIT 16`, host)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []RevivalPassage
	for rows.Next() {
		var passage RevivalPassage
		var raw []byte
		if err := rows.Scan(&passage.Key, &passage.User.ID, &passage.Character, &passage.User.SessionID, &passage.Source, &passage.Target, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &passage.Destination); err != nil {
			return nil, err
		}
		passage.User.Scope = "game"
		pending = append(pending, passage)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return pending, nil
}

func DiscardRevival(ctx context.Context, db *sql.DB, passage RevivalPassage) error {
	_, err := db.ExecContext(ctx, `DELETE FROM player_revival_passages WHERE request_key=$1 AND session_id=$2 AND grant_data IS NULL`,
		passage.Key, passage.User.SessionID)
	return err
}

func PublishRevival(ctx context.Context, db *sql.DB, passage RevivalPassage, grant admission.Grant) error {
	data, err := json.Marshal(grant)
	if err != nil {
		return err
	}
	_, err = postgres.InTx(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		if err := identity.LockGameSession(ctx, tx, passage.User); err != nil {
			return struct{}{}, err
		}
		updated, err := tx.ExecContext(ctx, `UPDATE player_revival_passages SET grant_data=$2,expires_at=$3,target_room=$5
			WHERE request_key=$1 AND session_id=$4 AND grant_data IS NULL`, passage.Key, data, grant.ExpiresAt,
			passage.User.SessionID, grant.Room.ID)
		if err != nil {
			return struct{}{}, err
		}
		count, err := updated.RowsAffected()
		if err != nil || count == 0 {
			return struct{}{}, err
		}
		return struct{}{}, inbox.NotifyTx(ctx, tx, passage.User.ID, "revival/"+passage.Key, "revival_ready",
			map[string]string{"source_room": passage.Source, "room": grant.Room.ID})
	})
	return err
}

func PruneRevivalPassages(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, `DELETE FROM player_revival_passages WHERE expires_at<=clock_timestamp()`)
	return err
}
