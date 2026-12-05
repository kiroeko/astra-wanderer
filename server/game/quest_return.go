package game

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

// QuestLanding is a location in the player's own permanent world.
type QuestLanding struct {
	Mode     string                  `json:"mode"`
	Position netcode.SpatialPosition `json:"position"`
}

func (landing QuestLanding) valid(layouts map[string]*exploration.Layout) bool {
	layout := layouts[landing.Mode]
	return layout != nil && !layout.Home && layout.Dungeon == nil && layout.ValidDungeonPosition(spatial.Point(landing.Position))
}

type questLandingReceipt struct {
	QuestLanding
	SourceRoom     string `json:"source_room"`
	SourceRevision uint32 `json:"source_revision"`
}

func (s *Service) recordQuestOrigin(ctx context.Context, tx *sql.Tx, account string, cursor *questCursor) error {
	if cursor.Origin != nil {
		return nil
	}
	save, err := readPlayerSave(ctx, tx, account)
	if err != nil {
		return err
	}
	point := save.Position
	// The main-map bookmark survives time spent as a guest or in another activity.
	err = tx.QueryRowContext(ctx, `SELECT x,y,z FROM personal_world_positions
		WHERE world_id=$1 AND mode_key=$2 AND character_id=$3`, save.WorldID, save.ResumeMap, save.ResumeCharacterID).
		Scan(&point.X, &point.Y, &point.Z)
	if err != nil && !postgres.IsMissing(err) {
		return err
	}
	cursor.Origin = &QuestLanding{Mode: save.ResumeMap, Position: point}
	if !cursor.Origin.valid(s.layouts) {
		cursor.Origin = &QuestLanding{Mode: save.SafeMap, Position: save.SafePosition}
	}
	raw, err := json.Marshal(cursor.Origin)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE player_quests SET origin=$3::jsonb WHERE account_id=$1 AND quest_key=$2`, account, cursor.Key, raw)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE player_saves SET away=TRUE WHERE account_id=$1`, account)
	return err
}

func (s *Service) stageQuestLanding(ctx context.Context, tx *sql.Tx, account string, quest QuestDefinition,
	cursor questCursor, member RoomObservation, completed bool) error {
	landing := cursor.Origin
	if completed && quest.CompletionReturn != nil {
		landing = quest.CompletionReturn
	}
	if landing == nil || !completed && member.Mode != quest.RoomVariant {
		return nil
	}
	root := landing.Mode
	if layout := s.layouts[root]; layout != nil && layout.Parent != "" {
		root = layout.Parent
	}
	world, err := scanMainWorld(tx.QueryRowContext(ctx, mainWorlds+` AND w.mode_key=$2`, account, root))
	if err != nil {
		return err
	}
	clear, err := s.worldLandingClear(ctx, tx, world.ID, landing.Mode, landing.Position)
	if err != nil {
		return err
	}
	if !clear {
		fallback, err := s.safeWorldLanding(ctx, tx, world)
		if err != nil {
			return err
		}
		landing = &fallback
	}
	receipt := questLandingReceipt{QuestLanding: *landing, SourceRoom: member.ID, SourceRevision: member.Actor.MotionRevision}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	var character string
	err = tx.QueryRowContext(ctx, `UPDATE player_saves SET world_id=$2,resume_map_key=$3,away=FALSE,quest_landing=$4::jsonb
		WHERE account_id=$1 RETURNING COALESCE(resume_character_id,protagonist_id)`, account, world.ID, landing.Mode, raw).Scan(&character)
	if err != nil {
		return err
	}
	return worlds.WritePersonalPosition(ctx, tx, world.ID, character, landing.Mode, landing.Position)
}
