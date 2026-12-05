package scene

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

type DungeonReturn struct {
	Source, Account, Character, Session, World, Mode, Owner string
	Landing                                                 Landing
	Arrived                                                 bool
}

func (d DungeonReturn) Caller() identity.Identity {
	return identity.Identity{Account: identity.Account{ID: d.Account}, SessionID: d.Session, Scope: "game"}
}

func ReadDungeonReturn(ctx context.Context, db worlds.StateReader, room string, caller identity.Identity, character string) (DungeonReturn, error) {
	receipt := DungeonReturn{Source: room, Account: caller.ID, Character: character, Session: caller.SessionID}
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT world_id,world_mode,world_owner,landing,completed_at IS NOT NULL FROM dungeon_returns
		WHERE source_room=$1 AND character_id=$2 AND account_id=$3 AND session_id=$4`,
		room, character, caller.ID, caller.SessionID).Scan(&receipt.World, &receipt.Mode, &receipt.Owner, &raw, &receipt.Arrived)
	if err == nil {
		err = json.Unmarshal(raw, &receipt.Landing)
	}
	return receipt, err
}

func ReadDungeonOrigin(ctx context.Context, db worlds.StateReader, activity, character, account, session string) (admission.WorldSeat, error) {
	var origin admission.WorldSeat
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT source FROM dungeon_entry_worlds
		WHERE activity_room=$1 AND character_id=$2 AND account_id=$3 AND session_id=$4`, activity, character, account, session).Scan(&raw)
	if err == nil {
		err = json.Unmarshal(raw, &origin)
	}
	return origin, err
}

func RecordDungeonOriginTx(ctx context.Context, tx *sql.Tx, room, character string, caller identity.Identity, source admission.WorldSeat) error {
	raw, err := json.Marshal(source)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO dungeon_entry_worlds(activity_room,character_id,account_id,session_id,source)
		VALUES($1,$2,$3,$4,$5::jsonb)`, room, character, caller.ID, caller.SessionID, raw)
	return err
}

func RecordDungeonReturnTicket(ctx context.Context, db *sql.DB, receipt DungeonReturn, room string) error {
	result, err := db.ExecContext(ctx, `UPDATE dungeon_returns SET target_room=$4,next_attempt=NULL
		WHERE source_room=$1 AND character_id=$2 AND session_id=$3`, receipt.Source, receipt.Character, receipt.Session, room)
	return postgres.ChangedRevision(result, err)
}

func StageDungeonReturnTx(ctx context.Context, tx *sql.Tx, receipt DungeonReturn) error {
	raw, err := json.Marshal(receipt.Landing)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO dungeon_returns
		(source_room,account_id,character_id,session_id,world_id,world_mode,world_owner,landing)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8::jsonb)
		ON CONFLICT (source_room,character_id) DO UPDATE SET session_id=EXCLUDED.session_id, world_id=EXCLUDED.world_id,
			world_mode=EXCLUDED.world_mode,world_owner=EXCLUDED.world_owner,landing=EXCLUDED.landing,
			target_room='',next_attempt=statement_timestamp(),completed_at=NULL
		WHERE dungeon_returns.session_id<>EXCLUDED.session_id`,
		receipt.Source, receipt.Account, receipt.Character, receipt.Session, receipt.World, receipt.Mode, receipt.Owner, raw)
	return err
}

func RedirectDungeonReturn(ctx context.Context, db *sql.DB, receipt DungeonReturn, world, mode string, landing Landing) error {
	raw, err := json.Marshal(landing)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `UPDATE dungeon_returns SET world_id=$4,world_mode=$5,world_owner=account_id,landing=$6::jsonb
		WHERE source_room=$1 AND character_id=$2 AND session_id=$3 AND completed_at IS NULL AND world_id=$7`,
		receipt.Source, receipt.Character, receipt.Session, world, mode, raw, receipt.World)
	return err
}

func DiscardDungeonReturn(ctx context.Context, db *sql.DB, receipt DungeonReturn) error {
	_, err := db.ExecContext(ctx, `DELETE FROM dungeon_returns
		WHERE source_room=$1 AND character_id=$2 AND session_id=$3`, receipt.Source, receipt.Character, receipt.Session)
	return err
}

func PollDungeonReturns(ctx context.Context, db *sql.DB, node string) ([]DungeonReturn, error) {
	// A still-held source seat can only be released by its authority. Once
	// gone, any room host may use the ordinary owned-world admission path.
	rows, err := db.QueryContext(ctx, `WITH due AS (
		SELECT d.source_room,d.character_id FROM dungeon_returns d
		JOIN auth_sessions a ON a.id=d.session_id AND a.account_id=d.account_id
		WHERE d.completed_at IS NULL AND d.next_attempt<=statement_timestamp()
			AND a.scope='game' AND a.revoked_at IS NULL AND NOT a.room_access_revoked AND a.refresh_expires>statement_timestamp()
			AND NOT EXISTS (
				SELECT 1 FROM hosted_seats s JOIN hosted_rooms r ON r.id=s.room_id JOIN room_hosts h ON h.id=r.host_id
				WHERE s.character_id=d.character_id AND s.room_id=d.source_room
					AND h.id<>$1 AND h.lease_until>statement_timestamp())
		ORDER BY d.next_attempt,d.source_room,d.character_id LIMIT 16 FOR UPDATE OF d SKIP LOCKED
	) UPDATE dungeon_returns d SET next_attempt=statement_timestamp()+INTERVAL '2 seconds'
		FROM due WHERE (d.source_room,d.character_id)=(due.source_room,due.character_id)
		RETURNING d.source_room,d.account_id,d.character_id,d.session_id,d.world_id,d.world_mode,d.world_owner,d.landing`, node)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var receipts []DungeonReturn
	for rows.Next() {
		var receipt DungeonReturn
		var raw []byte
		if err := rows.Scan(&receipt.Source, &receipt.Account, &receipt.Character, &receipt.Session, &receipt.World, &receipt.Mode, &receipt.Owner, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &receipt.Landing); err != nil {
			return nil, err
		}
		receipts = append(receipts, receipt)
	}
	return receipts, rows.Err()
}

func PruneDungeonReturns(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, `WITH expired AS (
		DELETE FROM dungeon_returns d WHERE
		d.created_at<statement_timestamp()-INTERVAL '1 day' OR NOT EXISTS (
			SELECT 1 FROM auth_sessions a WHERE a.id=d.session_id AND a.account_id=d.account_id
				AND a.revoked_at IS NULL AND NOT a.room_access_revoked AND a.refresh_expires>statement_timestamp())
	) DELETE FROM dungeon_entry_worlds e WHERE e.created_at<statement_timestamp()-INTERVAL '1 day'
		AND NOT EXISTS (SELECT 1 FROM hosted_rooms r WHERE r.id=e.activity_room)
		AND NOT EXISTS (SELECT 1 FROM dungeon_returns d WHERE d.source_room=e.activity_room AND d.character_id=e.character_id)`)
	return err
}
