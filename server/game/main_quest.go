package game

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

var errMainQuestGuests = &httpapi.HTTPError{Status: http.StatusConflict, Code: "main_quest_guests_present",
	Message: "the current world still has guest seats"}

func (catalog questCatalog) mainQuest(cursors map[string]questCursor) (QuestDefinition, bool) {
	for _, quest := range catalog {
		if quest.Kind == "main" && cursors[quest.Key].Entered {
			return quest, true
		}
	}
	return QuestDefinition{}, false
}

func lockQuestProgress(ctx context.Context, tx *sql.Tx, account string) error {
	var id string
	return tx.QueryRowContext(ctx, `SELECT account_id FROM player_saves WHERE account_id=$1 FOR NO KEY UPDATE`, account).Scan(&id)
}

func openMainQuestRun(ctx context.Context, tx *sql.Tx, account, quest, world string) error {
	if err := admission.SetVisitsSuspendedTx(ctx, tx, world, account, true); err != nil {
		return err
	}
	// Like room events, quest participation is timestamped by the host.
	_, err := tx.ExecContext(ctx, `INSERT INTO player_main_quest_runs(account_id,quest_key,world_id,started_at) VALUES($1,$2,$3,$4)`,
		account, quest, world, time.Now().UTC())
	return err
}

func closeMainQuestRun(ctx context.Context, tx *sql.Tx, account, quest string) error {
	var world string
	if err := tx.QueryRowContext(ctx, `UPDATE player_main_quest_runs SET ended_at=GREATEST(started_at,$3)
		WHERE account_id=$1 AND quest_key=$2 AND ended_at IS NULL RETURNING world_id`,
		account, quest, time.Now().UTC()).Scan(&world); err != nil {
		return err
	}
	return admission.SetVisitsSuspendedTx(ctx, tx, world, account, false)
}

func readMainQuestWorld(ctx context.Context, db questRowReader, account, quest string) (string, error) {
	var world string
	err := db.QueryRowContext(ctx, `SELECT world_id FROM player_main_quest_runs
		WHERE account_id=$1 AND quest_key=$2 AND ended_at IS NULL`, account, quest).Scan(&world)
	return world, err
}

type questRowReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *Service) startMainQuest(ctx context.Context, tx *sql.Tx, account string, quest QuestDefinition, member RoomObservation) error {
	if !member.Personal || member.WorldID == "" {
		return errQuestEntry
	}
	world, err := readMainWorld(ctx, tx, account, member.WorldID)
	if postgres.IsMissing(err) {
		return errQuestEntry
	}
	if err != nil {
		return err
	}
	layout := s.layouts[member.Mode]
	if member.Mode != world.Mode && (layout == nil || layout.Parent != world.Mode) {
		return errQuestEntry
	}
	if s.HasWorldGuests == nil {
		return errQuestActivity
	}
	guests, err := s.HasWorldGuests(ctx, tx, world.ID, account)
	if err != nil {
		return err
	}
	if guests {
		return errMainQuestGuests
	}
	if _, err := tx.ExecContext(ctx, `UPDATE player_quests SET playing=FALSE
		WHERE account_id=$1 AND quest_key<>$2 AND playing`, account, quest.Key); err != nil {
		return err
	}
	return openMainQuestRun(ctx, tx, account, quest.Key, world.ID)
}
