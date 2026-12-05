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
	world, err := s.ownedMainWorld(ctx, tx, account, member)
	if err != nil {
		return err
	}
	if s.HasWorldGuests == nil {
		return errQuestActivity
	}
	if err := s.requireWorldsWithoutGuests(ctx, tx, account, []string{world.ID}, errMainQuestGuests); err != nil {
		return err
	}
	if err := quests.PauseOtherDialoguesTx(ctx, tx, account, quest.Key); err != nil {
		return err
	}
	return quests.OpenMainRunTx(ctx, tx, account, quest.Key, world.ID)
}

// The room write transaction already locks the world against guest admission.
func (s *Service) ownedMainWorld(ctx context.Context, tx *sql.Tx, account string, member RoomObservation) (scene.MainWorld, error) {
	if !member.Personal || member.WorldID == "" {
		return scene.MainWorld{}, quests.ErrEntry
	}
	world, err := scene.ReadMainWorld(ctx, tx, account, member.WorldID)
	if postgres.IsMissing(err) || err == nil && !s.landings().InMainWorld(world.Mode, member.Mode) {
		return scene.MainWorld{}, quests.ErrEntry
	}
	return world, err
}
