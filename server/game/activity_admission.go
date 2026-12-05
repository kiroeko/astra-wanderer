package game

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/scene"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

var errDungeonActivity = &httpapi.HTTPError{Status: http.StatusConflict, Code: "dungeon_activity_in_progress",
	Message: "leave the current dungeon or preparation before entering another activity"}

func questUsesActivitySlot(quest quests.Definition) bool {
	return quest.Kind == "main" || quest.RestrictsActivity()
}

func (s *Service) dungeonMatchModes() []string {
	var modes []string
	for _, activity := range s.activities {
		if activity.Dungeon != nil && activity.Multiplayer {
			modes = append(modes, activity.Key)
		}
	}
	return modes
}

// The caller holds the save row through its change to the quest, dungeon party,
// reservation or match proposal. Each check reads the current owning record.
func (s *Service) requireDungeonSlotAvailableTx(ctx context.Context, tx *sql.Tx, account, exceptRoom, exceptBatch string) error {
	if s.HasDungeonSeat != nil {
		held, err := s.HasDungeonSeat(ctx, tx, account, exceptRoom)
		if err != nil {
			return err
		}
		if held {
			return errDungeonActivity
		}
	}
	entering, err := dungeons.HasEntryReservationTx(ctx, tx, account)
	if err != nil {
		return err
	}
	if entering {
		return errDungeonActivity
	}
	preparing, _, err := dungeons.PreparationTx(ctx, tx, account)
	if err != nil {
		return err
	}
	if preparing {
		return errDungeonActivity
	}
	matched, _, err := matchmaking.PreparationTx(ctx, tx, account, s.dungeonMatchModes(), exceptBatch)
	if err == nil && matched {
		return errDungeonActivity
	}
	return err
}

// AuthorizeDungeonProposalTx runs as the queue moves its candidates into
// preparation. A queued request by itself leaves the activity slot available.
func (s *Service) AuthorizeDungeonProposalTx(ctx context.Context, tx *sql.Tx, mode string, accounts []string) error {
	activity, found := s.activity(mode)
	if !found || activity.Dungeon == nil {
		return nil
	}
	if err := scene.LockActivityAccountsTx(ctx, tx, accounts...); err != nil {
		return err
	}
	at := time.Now()
	for _, account := range accounts {
		if err := s.checkDungeonMember(ctx, tx, activity, account, at); err != nil {
			return &matchmaking.ProposalRejected{Account: account, Cause: err}
		}
		if err := s.requireDungeonSlotAvailableTx(ctx, tx, account, "", ""); err != nil {
			return &matchmaking.ProposalRejected{Account: account, Cause: err}
		}
	}
	return nil
}
