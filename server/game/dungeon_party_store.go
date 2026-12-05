package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type DungeonParty struct {
	ID           string               `json:"id"`
	Owner        string               `json:"owner_id"`
	World        string               `json:"world_id"`
	SourceRoom   string               `json:"source_room"`
	SourceMap    string               `json:"source_map"`
	SourceEpoch  string               `json:"-"`
	Activity     string               `json:"activity"`
	Entrance     string               `json:"entrance"`
	ReadyUntil   time.Time            `json:"ready_until"`
	Started      bool                 `json:"started"`
	ActivityRoom string               `json:"activity_room,omitempty"`
	EndedAt      *time.Time           `json:"ended_at,omitempty"`
	Members      []DungeonPartyMember `json:"members"`
}

type DungeonPartyMember struct {
	Account   string `json:"account_id"`
	Character string `json:"character_id,omitempty"`
	Accepted  bool   `json:"accepted"`
}

func (p DungeonParty) member(account string) DungeonPartyMember {
	index := slices.IndexFunc(p.Members, func(m DungeonPartyMember) bool { return m.Account == account })
	if index < 0 {
		return DungeonPartyMember{}
	}
	return p.Members[index]
}

const dungeonPartyDetails = `p.id,p.owner_id,p.world_id,p.source_room,p.source_map,p.source_epoch,p.activity_key,p.entrance_key,
	p.ready_until,p.started,COALESCE(p.activity_room,''),p.ended_at,
	COALESCE((SELECT jsonb_agg(jsonb_build_object('account_id',m.account_id,'character_id',m.character_id,
		'accepted',m.accepted_at IS NOT NULL) ORDER BY m.account_id)
		FROM dungeon_party_members m WHERE m.party_id=p.id),'[]'::jsonb)`

func scanDungeonParty(row interface{ Scan(...any) error }) (DungeonParty, error) {
	var p DungeonParty
	var members []byte
	err := row.Scan(&p.ID, &p.Owner, &p.World, &p.SourceRoom, &p.SourceMap, &p.SourceEpoch, &p.Activity, &p.Entrance,
		&p.ReadyUntil, &p.Started, &p.ActivityRoom, &p.EndedAt, &members)
	if postgres.IsMissing(err) {
		return DungeonParty{}, postgres.ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal(members, &p.Members)
	}
	return p, err
}

type dungeonPartyReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readDungeonParty(ctx context.Context, db dungeonPartyReader, party, account string) (DungeonParty, error) {
	return scanDungeonParty(db.QueryRowContext(ctx, `SELECT `+dungeonPartyDetails+` FROM dungeon_parties p JOIN dungeon_party_members viewer
		ON viewer.party_id=p.id AND viewer.account_id=$2 WHERE p.id=$1`, party, account))
}

func (s *Service) stagePartyReturnLanding(ctx context.Context, party DungeonParty, account, character string) (QuestLanding, error) {
	return postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (QuestLanding, error) {
		var stored []byte
		err := tx.QueryRowContext(ctx, `SELECT return_landing FROM dungeon_party_members
			WHERE party_id=$1 AND account_id=$2 AND character_id=$3 FOR UPDATE`, party.ID, account, character).Scan(&stored)
		if err != nil {
			return QuestLanding{}, err
		}
		if len(stored) != 0 {
			var landing QuestLanding
			err := json.Unmarshal(stored, &landing)
			return landing, err
		}
		landing, err := s.personalSafeLanding(ctx, tx, party.World, party.Owner, account)
		if err != nil {
			return QuestLanding{}, err
		}
		raw, err := json.Marshal(landing)
		if err != nil {
			return QuestLanding{}, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE dungeon_party_members SET return_landing=$4::jsonb
			WHERE party_id=$1 AND account_id=$2 AND character_id=$3`, party.ID, account, character, raw)
		return landing, err
	})
}

func lockDungeonParty(ctx context.Context, tx *sql.Tx, party, account string) (DungeonParty, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT p.id FROM dungeon_parties p JOIN dungeon_party_members viewer
		ON viewer.party_id=p.id AND viewer.account_id=$2 WHERE p.id=$1 FOR UPDATE OF p`, party, account).Scan(&id)
	if postgres.IsMissing(err) {
		return DungeonParty{}, postgres.ErrNotFound
	}
	if err != nil {
		return DungeonParty{}, err
	}
	// A member can change readiness while this transaction waits for the party
	// lock. Read the roster after acquiring the lock to see the committed vote.
	return readDungeonParty(ctx, tx, id, account)
}

func readDungeonPartyForRoom(ctx context.Context, db dungeonPartyReader, room, account string) (DungeonParty, error) {
	return scanDungeonParty(db.QueryRowContext(ctx, `SELECT `+dungeonPartyDetails+` FROM dungeon_parties p
		JOIN dungeon_party_members viewer ON viewer.party_id=p.id AND viewer.account_id=$2 WHERE p.activity_room=$1`, room, account))
}

func dungeonPartyFormation(ctx context.Context, tx *sql.Tx, room directory.RoomView, anchor characters.Profile) (json.RawMessage, error) {
	var formation json.RawMessage
	err := tx.QueryRowContext(ctx, `SELECT m.ready_formation FROM dungeon_parties p
		JOIN dungeon_party_members m ON m.party_id=p.id
		WHERE p.activity_room=$1 AND p.source_room=$2 AND p.activity_key=$3 AND p.ended_at IS NULL
		AND m.account_id=$4 AND m.character_id=$5`, room.ID, room.ParentRoom, room.Mode, anchor.AccountID, anchor.ID).Scan(&formation)
	if postgres.IsMissing(err) {
		return nil, postgres.ErrConflict
	}
	return formation, err
}

func listDungeonParties(ctx context.Context, db *sql.DB, account string) ([]DungeonParty, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+dungeonPartyDetails+` FROM dungeon_parties p JOIN dungeon_party_members viewer
		ON viewer.party_id=p.id WHERE viewer.account_id=$1 AND p.ended_at IS NULL
		AND (p.activity_room IS NOT NULL OR p.ready_until>statement_timestamp()) ORDER BY p.ready_until DESC,p.id LIMIT 32`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]DungeonParty, 0)
	for rows.Next() {
		p, err := scanDungeonParty(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, p)
	}
	return result, rows.Err()
}

func insertDungeonParty(ctx context.Context, tx *sql.Tx, p DungeonParty, request string) (DungeonParty, error) {
	accounts := make([]string, len(p.Members))
	for i, member := range p.Members {
		accounts[i] = member.Account
	}
	roster, err := json.Marshal(accounts)
	if err != nil {
		return DungeonParty{}, err
	}
	var id string
	err = tx.QueryRowContext(ctx, `INSERT INTO dungeon_parties
		(id,owner_id,world_id,request_key,source_room,source_map,source_epoch,activity_key,entrance_key,requested_members)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::jsonb) ON CONFLICT(owner_id,request_key) DO NOTHING RETURNING id`,
		p.ID, p.Owner, p.World, request, p.SourceRoom, p.SourceMap, p.SourceEpoch, p.Activity, p.Entrance, roster).Scan(&id)
	if postgres.IsMissing(err) {
		existing, err := scanDungeonParty(tx.QueryRowContext(ctx, `SELECT `+dungeonPartyDetails+` FROM dungeon_parties p
			WHERE p.owner_id=$1 AND p.request_key=$2`, p.Owner, request))
		if err != nil {
			return DungeonParty{}, err
		}
		var sameRoster bool
		if err := tx.QueryRowContext(ctx, "SELECT requested_members=$2::jsonb FROM dungeon_parties WHERE id=$1",
			existing.ID, roster).Scan(&sameRoster); err != nil {
			return DungeonParty{}, err
		}
		if existing.World != p.World || existing.SourceRoom != p.SourceRoom || existing.SourceEpoch != p.SourceEpoch ||
			existing.Activity != p.Activity || existing.Entrance != p.Entrance || !sameRoster {
			return DungeonParty{}, postgres.ErrConflict
		}
		return existing, nil
	}
	if err != nil {
		return DungeonParty{}, err
	}
	for _, member := range p.Members {
		result, err := tx.ExecContext(ctx, `INSERT INTO dungeon_party_members(party_id,account_id,accepted_at)
			SELECT $1,a.id,CASE WHEN a.id=$3 THEN statement_timestamp() END FROM accounts a
			WHERE a.id=$2 AND a.deletion_requested_at IS NULL`, id, member.Account, p.Owner)
		if err := postgres.ChangedRevision(result, err); err != nil {
			return DungeonParty{}, err
		}
		if member.Account != p.Owner {
			if err := inbox.NotifyTx(ctx, tx, member.Account, "dungeon-invite/"+id, "dungeon_party_invite",
				map[string]string{"party_id": id, "account_id": p.Owner, "activity": p.Activity}); err != nil {
				return DungeonParty{}, err
			}
		}
	}
	return readDungeonParty(ctx, tx, id, p.Owner)
}

func dungeonPreparation(ctx context.Context, tx *sql.Tx, account string) (preparing, ready bool, err error) {
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*)>0,COALESCE(bool_or(p.started OR m.character_id IS NOT NULL),FALSE)
		FROM dungeon_parties p JOIN dungeon_party_members m ON m.party_id=p.id
		WHERE m.account_id=$1 AND m.accepted_at IS NOT NULL AND p.ended_at IS NULL
			AND p.ready_until>statement_timestamp()`, account).Scan(&preparing, &ready)
	return
}

func assignDungeonPartyRoom(ctx context.Context, db *sql.DB, party, room string) error {
	result, err := db.ExecContext(ctx, `UPDATE dungeon_parties SET activity_room=$2 WHERE id=$1 AND started
		AND ended_at IS NULL AND (activity_room IS NULL OR activity_room=$2)`, party, room)
	return postgres.ChangedRevision(result, err)
}

func (s *Service) PruneDungeonParties(ctx context.Context) error {
	if s.ActivityRooms == nil {
		return nil
	}
	db := s.Store.DB()
	at := time.Now()
	for _, activity := range s.activities {
		if activity.Dungeon == nil || activity.Dungeon.Schedule.Allows(at) {
			continue
		}
		if _, err := db.ExecContext(ctx, `UPDATE dungeon_parties SET ended_at=statement_timestamp()
			WHERE activity_key=$1 AND NOT started AND ended_at IS NULL`, activity.Key); err != nil {
			return err
		}
	}
	type instance struct{ party, room string }
	instances, err := postgres.InTx(ctx, db, func(tx *sql.Tx) ([]instance, error) {
		if _, err := tx.ExecContext(ctx, `DELETE FROM dungeon_parties WHERE id IN (SELECT id FROM dungeon_parties
			WHERE ended_at <= statement_timestamp()-interval '1 day' ORDER BY ended_at,id LIMIT 128 FOR UPDATE SKIP LOCKED)`); err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `UPDATE dungeon_parties SET check_after=statement_timestamp()+interval '1 minute'
			WHERE id IN (SELECT id FROM dungeon_parties WHERE ended_at IS NULL AND check_after<=statement_timestamp()
				ORDER BY check_after,id LIMIT 32 FOR UPDATE SKIP LOCKED) RETURNING id, COALESCE(activity_room,'')`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var batch []instance
		for rows.Next() {
			var current instance
			if err := rows.Scan(&current.party, &current.room); err != nil {
				return nil, err
			}
			batch = append(batch, current)
		}
		return batch, rows.Err()
	})
	if err != nil {
		return err
	}
	for _, instance := range instances {
		if instance.room != "" {
			live, err := s.ActivityRooms.ActivityAlive(ctx, instance.room)
			if err != nil {
				return err
			}
			if live {
				continue
			}
		}
		if _, err := db.ExecContext(ctx, `UPDATE dungeon_parties SET ended_at=statement_timestamp()
			WHERE id=$1 AND ended_at IS NULL AND activity_room IS NOT DISTINCT FROM NULLIF($2,'')
			AND ready_until<=statement_timestamp()`, instance.party, instance.room); err != nil {
			return err
		}
	}
	return nil
}
