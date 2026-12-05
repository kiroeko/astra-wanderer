package scene

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

type LandingReceipt struct {
	Landing
	SourceRoom     string `json:"source_room"`
	SourceRevision uint32 `json:"source_revision"`
}

type Bookmark struct {
	World, Map, Character, DungeonRoom string
	HomeWorld                          string
	Away                               bool
}

func WriteBookmarkTx(ctx context.Context, tx *sql.Tx, account, protagonist string, bookmark Bookmark) error {
	result, err := tx.ExecContext(ctx, `INSERT INTO player_saves (account_id,protagonist_id,world_id,resume_character_id,away,resume_map_key,resume_home_world_id)
		SELECT c.account_id,c.id,w.id,resume.id,$5,$6,NULLIF($7,'') FROM characters c JOIN world_states w ON w.owner_id=c.account_id
		JOIN player_main_worlds home ON home.world_id=w.id
		JOIN characters resume ON resume.account_id=c.account_id AND resume.id=$4
		WHERE c.id=$2 AND c.account_id=$1 AND w.id=$3 AND w.personal
		ON CONFLICT (account_id) DO UPDATE
		SET protagonist_id=EXCLUDED.protagonist_id, world_id=EXCLUDED.world_id,
		    resume_character_id=EXCLUDED.resume_character_id,away=EXCLUDED.away,resume_map_key=EXCLUDED.resume_map_key,
		    resume_home_world_id=EXCLUDED.resume_home_world_id`,
		account, protagonist, bookmark.World, bookmark.Character, bookmark.Away, bookmark.Map, bookmark.HomeWorld)
	return postgres.ChangedRevision(result, err)
}

func CheckpointBookmarkTx(ctx context.Context, tx *sql.Tx, account string, bookmark Bookmark, ownPermanent bool) error {
	_, err := tx.ExecContext(ctx, `UPDATE player_saves SET resume_character_id=$2::varchar,away=$3,world_id=$4::varchar,
		resume_map_key=$5::varchar,dungeon_room=$6::varchar,resume_home_world_id=NULL,
		home_landing=CASE WHEN $7 THEN NULL ELSE home_landing END
		WHERE account_id=$1 AND ((resume_character_id,away,world_id,resume_map_key,dungeon_room)
			IS DISTINCT FROM ($2::varchar,$3,$4::varchar,$5::varchar,$6::varchar) OR resume_home_world_id IS NOT NULL
			OR ($7 AND home_landing IS NOT NULL))`,
		account, bookmark.Character, bookmark.Away, bookmark.World, bookmark.Map, bookmark.DungeonRoom, ownPermanent)
	return err
}

func ClearHomeBookmarkTx(ctx context.Context, tx *sql.Tx, account string) error {
	_, err := tx.ExecContext(ctx, `UPDATE player_saves SET resume_home_world_id=NULL WHERE account_id=$1 AND resume_home_world_id IS NOT NULL`, account)
	return err
}

func MarkAwayTx(ctx context.Context, tx *sql.Tx, account string) error {
	_, err := tx.ExecContext(ctx, `UPDATE player_saves SET away=TRUE WHERE account_id=$1`, account)
	return err
}

func RecordVisitOriginTx(ctx context.Context, tx *sql.Tx, account string, origin VisitOrigin) error {
	raw, err := json.Marshal(origin)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE player_saves SET visit_origin=COALESCE(visit_origin,$2::jsonb),away=TRUE WHERE account_id=$1`, account, raw)
	return err
}

func StageVisitReturnTx(ctx context.Context, tx *sql.Tx, account, world string, target Landing, home bool) error {
	if home {
		landing, err := json.Marshal(VisitOrigin{World: world, Landing: target})
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE player_saves SET home_landing=$2::jsonb,visit_origin=NULL WHERE account_id=$1`, account, landing)
		return err
	}
	landing, err := json.Marshal(LandingReceipt{Landing: target})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE player_saves SET world_id=$2,resume_map_key=$3,away=FALSE,
		quest_landing=$4::jsonb,home_landing=NULL,visit_origin=NULL WHERE account_id=$1`, account, world, target.Mode, landing)
	return err
}

func StageQuestLandingTx(ctx context.Context, tx *sql.Tx, account, world string, receipt LandingReceipt) error {
	raw, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	var character string
	err = tx.QueryRowContext(ctx, `UPDATE player_saves SET world_id=$2,resume_map_key=$3,away=FALSE,quest_landing=$4::jsonb
		WHERE account_id=$1 RETURNING COALESCE(resume_character_id,protagonist_id)`, account, world, receipt.Mode, raw).Scan(&character)
	if err != nil {
		return err
	}
	return worlds.WritePersonalPosition(ctx, tx, world, character, receipt.Mode, receipt.Position)
}

func ClearQuestLandingTx(ctx context.Context, tx *sql.Tx, account string) error {
	_, err := tx.ExecContext(ctx, `UPDATE player_saves SET quest_landing=NULL WHERE account_id=$1`, account)
	return err
}

func ClearDungeonBookmarkTx(ctx context.Context, tx *sql.Tx, account string) error {
	_, err := tx.ExecContext(ctx, `UPDATE player_saves SET dungeon_room='' WHERE account_id=$1`, account)
	return err
}
