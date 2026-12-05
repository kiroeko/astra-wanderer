package game

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/scene"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

func (s *Service) recordQuestOrigin(ctx context.Context, tx *sql.Tx, account string, cursor *quests.Cursor) error {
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
	cursor.Origin = &scene.Landing{Mode: save.ResumeMap, Position: point}
	if !cursor.Origin.Valid(s.layouts) {
		cursor.Origin = &scene.Landing{Mode: save.SafeMap, Position: save.SafePosition}
	}
	if err := quests.SetOriginTx(ctx, tx, account, cursor.Key, cursor.Origin); err != nil {
		return err
	}
	return scene.MarkAwayTx(ctx, tx, account)
}

func (s *Service) stageQuestLanding(ctx context.Context, tx *sql.Tx, account string, quest quests.Definition,
	cursor quests.Cursor, member RoomObservation, completed bool) error {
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
	world, err := scene.ReadMainWorldByMode(ctx, tx, account, root)
	if err != nil {
		return err
	}
	clear, err := s.landings().LandingClear(ctx, tx, world.ID, landing.Mode, landing.Position)
	if err != nil {
		return err
	}
	if !clear {
		fallback, err := s.landings().SafeWorldLanding(ctx, tx, world)
		if err != nil {
			return err
		}
		landing = &fallback
	}
	receipt := scene.LandingReceipt{Landing: *landing, SourceRoom: member.ID, SourceRevision: member.Actor.MotionRevision}
	return scene.StageQuestLandingTx(ctx, tx, account, world.ID, receipt)
}
