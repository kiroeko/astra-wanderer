package game

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/scene"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

var errMainQuestGuests = &httpapi.HTTPError{Status: http.StatusConflict, Code: "main_quest_guests_present",
	Message: "the current world still has guest seats"}

func (s *Service) startMainQuest(ctx context.Context, tx *sql.Tx, account string, quest quests.Definition, member RoomObservation) error {
	if !member.Personal || member.WorldID == "" {
		return quests.ErrEntry
	}
	world, err := scene.ReadMainWorld(ctx, tx, account, member.WorldID)
	if postgres.IsMissing(err) {
		return quests.ErrEntry
	}
	if err != nil {
		return err
	}
	layout := s.layouts[member.Mode]
	if member.Mode != world.Mode && (layout == nil || layout.Parent != world.Mode) {
		return quests.ErrEntry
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
	if err := quests.PauseOtherDialoguesTx(ctx, tx, account, quest.Key); err != nil {
		return err
	}
	return quests.OpenMainRunTx(ctx, tx, account, quest.Key, world.ID)
}
