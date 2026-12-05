package dungeons

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/scene"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

var (
	ErrInviteBusy = &httpapi.HTTPError{Status: http.StatusConflict, Code: "dungeon_invite_busy",
		Message: "a player already has an unanswered dungeon invitation"}
	ErrInviteExpired = &httpapi.HTTPError{Status: http.StatusConflict, Code: "dungeon_invite_expired",
		Message: "the dungeon invitation has expired"}
)

type Party struct {
	ID           string        `json:"id"`
	Owner        string        `json:"owner_id"`
	World        string        `json:"world_id"`
	SourceRoom   string        `json:"source_room"`
	SourceMap    string        `json:"source_map"`
	SourceEpoch  string        `json:"-"`
	Activity     string        `json:"activity"`
	Entrance     string        `json:"entrance"`
	InviteUntil  time.Time     `json:"invite_until"`
	ReadyUntil   time.Time     `json:"ready_until"`
	Started      bool          `json:"started"`
	ActivityRoom string        `json:"activity_room,omitempty"`
	EndedAt      *time.Time    `json:"ended_at,omitempty"`
	Members      []PartyMember `json:"members"`
}

type PartyMember struct {
	Account   string `json:"account_id"`
	Character string `json:"character_id,omitempty"`
	Accepted  bool   `json:"accepted"`
}

func (p Party) Member(account string) PartyMember {
	index := slices.IndexFunc(p.Members, func(m PartyMember) bool { return m.Account == account })
	if index < 0 {
		return PartyMember{}
	}
	return p.Members[index]
}

const dungeonPartyDetails = `p.id,p.owner_id,p.world_id,p.source_room,p.source_map,p.source_epoch,p.activity_key,p.entrance_key,
	p.invite_until,p.ready_until,p.started,COALESCE(p.activity_room,''),p.ended_at,
	COALESCE((SELECT jsonb_agg(jsonb_build_object('account_id',m.account_id,'character_id',m.character_id,
		'accepted',m.accepted_at IS NOT NULL) ORDER BY m.account_id)
		FROM dungeon_party_members m WHERE m.party_id=p.id AND (m.accepted_at IS NOT NULL OR p.invite_until>statement_timestamp())),'[]'::jsonb)`

func scanDungeonParty(row interface{ Scan(...any) error }) (Party, error) {
	var p Party
	var members []byte
	err := row.Scan(&p.ID, &p.Owner, &p.World, &p.SourceRoom, &p.SourceMap, &p.SourceEpoch, &p.Activity, &p.Entrance,
		&p.InviteUntil, &p.ReadyUntil, &p.Started, &p.ActivityRoom, &p.EndedAt, &members)
	if postgres.IsMissing(err) {
		return Party{}, postgres.ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal(members, &p.Members)
	}
	return p, err
}

type rowReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func ReadParty(ctx context.Context, db rowReader, party, account string) (Party, error) {
	return scanDungeonParty(db.QueryRowContext(ctx, `SELECT `+dungeonPartyDetails+` FROM dungeon_parties p JOIN dungeon_party_members viewer
		ON viewer.party_id=p.id AND viewer.account_id=$2 WHERE p.id=$1`, party, account))
}

func LockPartyTx(ctx context.Context, tx *sql.Tx, party, account string) (Party, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT p.id FROM dungeon_parties p JOIN dungeon_party_members viewer
		ON viewer.party_id=p.id AND viewer.account_id=$2 WHERE p.id=$1 FOR UPDATE OF p`, party, account).Scan(&id)
	if postgres.IsMissing(err) {
		return Party{}, postgres.ErrNotFound
	}
	if err != nil {
		return Party{}, err
	}
	// A member can change readiness while this transaction waits for the party
	// lock. Read the roster after acquiring the lock to see the committed vote.
	return ReadParty(ctx, tx, id, account)
}

func ReadPartyForRoom(ctx context.Context, db rowReader, room, account string) (Party, error) {
	return scanDungeonParty(db.QueryRowContext(ctx, `SELECT `+dungeonPartyDetails+` FROM dungeon_parties p
		JOIN dungeon_party_members viewer ON viewer.party_id=p.id AND viewer.account_id=$2 WHERE p.activity_room=$1`, room, account))
}

func PartyFormationTx(ctx context.Context, tx *sql.Tx, room directory.RoomView, anchor characters.Profile) (json.RawMessage, error) {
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

func ListParties(ctx context.Context, db *sql.DB, account string) ([]Party, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+dungeonPartyDetails+` FROM dungeon_parties p JOIN dungeon_party_members viewer
		ON viewer.party_id=p.id WHERE viewer.account_id=$1 AND p.ended_at IS NULL
		AND (viewer.accepted_at IS NOT NULL OR p.invite_until>statement_timestamp())
		AND (p.activity_room IS NOT NULL OR p.ready_until>statement_timestamp()) ORDER BY p.ready_until DESC,p.id LIMIT 32`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]Party, 0)
	for rows.Next() {
		p, err := scanDungeonParty(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, p)
	}
	return result, rows.Err()
}

func AcceptPartyTx(ctx context.Context, tx *sql.Tx, party, account string) (Party, error) {
	result, err := tx.ExecContext(ctx, `UPDATE dungeon_party_members m SET accepted_at=clock_timestamp() FROM dungeon_parties p
		WHERE p.id=$1 AND m.party_id=p.id AND m.account_id=$2 AND m.accepted_at IS NULL
		AND NOT p.started AND p.ended_at IS NULL AND LEAST(p.invite_until,p.ready_until)>clock_timestamp()`, party, account)
	if err := postgres.ChangedRevision(result, err); postgres.IsMissing(err) || err == postgres.ErrConflict {
		return Party{}, ErrInviteExpired
	} else if err != nil {
		return Party{}, err
	}
	return ReadParty(ctx, tx, party, account)
}

func SetPartyReadyTx(ctx context.Context, tx *sql.Tx, party, account, character string, formation json.RawMessage) (Party, error) {
	if _, err := tx.ExecContext(ctx, `UPDATE dungeon_party_members SET character_id=NULLIF($3,''),ready_formation=$4::jsonb
		WHERE party_id=$1 AND account_id=$2`, party, account, character, formation); err != nil {
		return Party{}, err
	}
	return ReadParty(ctx, tx, party, account)
}

func RemovePartyMemberTx(ctx context.Context, tx *sql.Tx, party, owner, guest string) (Party, error) {
	if _, err := tx.ExecContext(ctx, `DELETE FROM dungeon_party_members WHERE party_id=$1 AND account_id=$2`, party, guest); err != nil {
		return Party{}, err
	}
	return ReadParty(ctx, tx, party, owner)
}

func LeavePreparationTx(ctx context.Context, tx *sql.Tx, party Party, account string) error {
	if party.EndedAt != nil {
		return nil
	}
	if party.Started {
		return postgres.ErrConflict
	}
	if party.Owner == account {
		_, err := tx.ExecContext(ctx, `UPDATE dungeon_parties SET ended_at=clock_timestamp() WHERE id=$1`, party.ID)
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM dungeon_party_members WHERE party_id=$1 AND account_id=$2`, party.ID, account)
	return err
}

func StartPartyTx(ctx context.Context, tx *sql.Tx, party, owner string, deadline time.Time) (Party, error) {
	if _, err := tx.ExecContext(ctx, `UPDATE dungeon_parties SET started=TRUE,ready_until=$2,check_after=$2
		WHERE id=$1`, party, deadline); err != nil {
		return Party{}, err
	}
	return ReadParty(ctx, tx, party, owner)
}

func EndPartiesForRoom(ctx context.Context, db *sql.DB, room string) error {
	_, err := db.ExecContext(ctx, `UPDATE dungeon_parties SET ended_at=statement_timestamp()
		WHERE activity_room=$1 AND ended_at IS NULL`, room)
	return err
}

func CreatePartyTx(ctx context.Context, tx *sql.Tx, p Party, request string, replyWindow time.Duration, checkOwner func() error) (Party, error) {
	if replyWindow.Microseconds() <= 0 {
		return Party{}, postgres.ErrInvalid
	}
	accounts := make([]string, len(p.Members))
	for i, member := range p.Members {
		accounts[i] = member.Account
	}
	if err := scene.LockActivityAccountsTx(ctx, tx, accounts...); err != nil {
		return Party{}, err
	}
	roster, err := json.Marshal(accounts)
	if err != nil {
		return Party{}, err
	}
	var id string
	err = tx.QueryRowContext(ctx, `INSERT INTO dungeon_parties
		(id,owner_id,world_id,request_key,source_room,source_map,source_epoch,activity_key,entrance_key,requested_members,invite_until)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::jsonb,statement_timestamp()+$11::bigint*interval '1 microsecond')
		ON CONFLICT(owner_id,request_key) DO NOTHING RETURNING id,invite_until`, p.ID, p.Owner, p.World, request,
		p.SourceRoom, p.SourceMap, p.SourceEpoch, p.Activity, p.Entrance, roster, replyWindow.Microseconds()).Scan(&id, &p.InviteUntil)
	if postgres.IsMissing(err) {
		existing, err := scanDungeonParty(tx.QueryRowContext(ctx, `SELECT `+dungeonPartyDetails+` FROM dungeon_parties p
			WHERE p.owner_id=$1 AND p.request_key=$2`, p.Owner, request))
		if err != nil {
			return Party{}, err
		}
		var sameRoster bool
		if err := tx.QueryRowContext(ctx, "SELECT requested_members=$2::jsonb FROM dungeon_parties WHERE id=$1",
			existing.ID, roster).Scan(&sameRoster); err != nil {
			return Party{}, err
		}
		if existing.World != p.World || existing.SourceRoom != p.SourceRoom || existing.SourceEpoch != p.SourceEpoch ||
			existing.Activity != p.Activity || existing.Entrance != p.Entrance || !sameRoster {
			return Party{}, postgres.ErrConflict
		}
		return existing, nil
	}
	if err != nil {
		return Party{}, err
	}
	if checkOwner != nil {
		if err := checkOwner(); err != nil {
			return Party{}, err
		}
	}
	var pending bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM dungeon_party_members m JOIN dungeon_parties p ON p.id=m.party_id
		WHERE m.account_id=ANY($1::varchar[]) AND m.account_id<>$2 AND m.accepted_at IS NULL
		AND NOT p.started AND p.ended_at IS NULL AND LEAST(p.invite_until,p.ready_until)>clock_timestamp())`, accounts, p.Owner).Scan(&pending); err != nil {
		return Party{}, err
	}
	if pending {
		return Party{}, ErrInviteBusy
	}
	for _, member := range p.Members {
		result, err := tx.ExecContext(ctx, `INSERT INTO dungeon_party_members(party_id,account_id,accepted_at)
			SELECT $1,a.id,CASE WHEN a.id=$3 THEN statement_timestamp() END FROM accounts a
			WHERE a.id=$2 AND a.deletion_requested_at IS NULL`, id, member.Account, p.Owner)
		if err := postgres.ChangedRevision(result, err); err != nil {
			return Party{}, err
		}
		if member.Account != p.Owner {
			if err := inbox.NotifyTx(ctx, tx, member.Account, "dungeon-invite/"+id, "dungeon_party_invite",
				map[string]any{"party_id": id, "account_id": p.Owner, "activity": p.Activity, "invite_until": p.InviteUntil}); err != nil {
				return Party{}, err
			}
		}
	}
	return ReadParty(ctx, tx, id, p.Owner)
}

func PreparationTx(ctx context.Context, tx *sql.Tx, account string) (preparing, ready bool, err error) {
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*)>0,COALESCE(bool_or(p.started OR m.character_id IS NOT NULL),FALSE)
		FROM dungeon_parties p JOIN dungeon_party_members m ON m.party_id=p.id
		WHERE m.account_id=$1 AND m.accepted_at IS NOT NULL AND p.ended_at IS NULL
			AND p.ready_until>statement_timestamp() AND m.return_landing IS NULL
		AND EXISTS (SELECT 1 FROM dungeon_party_members guest WHERE guest.party_id=p.id AND guest.account_id<>p.owner_id
			AND (guest.accepted_at IS NOT NULL OR p.invite_until>statement_timestamp()))
			AND NOT EXISTS (SELECT 1 FROM dungeon_returns r WHERE r.source_room=p.activity_room AND r.account_id=m.account_id)`, account).Scan(&preparing, &ready)
	return
}

func AssignPartyRoom(ctx context.Context, db *sql.DB, party, room string) error {
	result, err := db.ExecContext(ctx, `UPDATE dungeon_parties SET activity_room=$2 WHERE id=$1 AND started
		AND ended_at IS NULL AND (activity_room IS NULL OR activity_room=$2)`, party, room)
	return postgres.ChangedRevision(result, err)
}

func PartyReturnLanding(ctx context.Context, db *sql.DB, maps scene.Maps, party Party, account, character string) (scene.Landing, error) {
	return postgres.InTx(ctx, db, func(tx *sql.Tx) (scene.Landing, error) {
		var stored []byte
		err := tx.QueryRowContext(ctx, `SELECT return_landing FROM dungeon_party_members
			WHERE party_id=$1 AND account_id=$2 AND character_id=$3 FOR UPDATE`, party.ID, account, character).Scan(&stored)
		if err != nil {
			return scene.Landing{}, err
		}
		if len(stored) != 0 {
			var landing scene.Landing
			err := json.Unmarshal(stored, &landing)
			return landing, err
		}
		landing, err := maps.PersonalSafeLanding(ctx, tx, party.World, party.Owner, account)
		if err != nil {
			return scene.Landing{}, err
		}
		raw, err := json.Marshal(landing)
		if err != nil {
			return scene.Landing{}, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE dungeon_party_members SET return_landing=$4::jsonb
			WHERE party_id=$1 AND account_id=$2 AND character_id=$3`, party.ID, account, character, raw)
		return landing, err
	})
}
