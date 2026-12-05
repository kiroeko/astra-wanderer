package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

var errQuestRoomClosing = &httpapi.HTTPError{Status: http.StatusConflict, Code: "quest_room_closing",
	Message: "the previous quest scene is still closing"}

func saveQuestRoomProjection(ctx context.Context, tx *sql.Tx, member RoomObservation, account string,
	policy combat.ActivityPolicy, retire bool, landing *netcode.SpatialPosition) (quests.RoomProjection, error) {
	if !retire && policy.Revision == 0 {
		return quests.RoomProjection{}, nil
	}
	var activity []byte
	if !retire {
		seat := member.Actor.ControlledBy
		if seat == 0 {
			seat = member.Actor.ID
		}
		var err error
		activity, err = json.Marshal(combat.ActivityUpdate{Seat: seat, Policy: policy, Landing: landing})
		if err != nil {
			return quests.RoomProjection{}, err
		}
	}
	return quests.QueueProjectionTx(ctx, tx, member.ID, account, activity, retire)
}

func (s *Service) checkQuestRoomAdmission(ctx context.Context, room, account string) error {
	retiring, err := quests.RetirementPending(ctx, s.Store.DB(), room, account)
	if err == nil && retiring {
		return errQuestRoomClosing
	}
	return err
}

func (s *Service) applyQuestRoomProjection(ctx context.Context, projection quests.RoomProjection) error {
	if projection.Retire {
		if s.CloseQuestRoom == nil {
			return nil
		}
		if err := s.CloseQuestRoom(ctx, projection.Room, projection.Account); err != nil &&
			!errors.Is(err, postgres.ErrNotFound) && !errors.Is(err, netcode.ErrRoomClosed) {
			return err
		}
		if err := quests.ClearDungeonRetry(ctx, s.Store.DB(), projection.Account, projection.Room); err != nil {
			return err
		}
	} else {
		if s.SignalRoom == nil {
			return nil
		}
		if err := s.deliverRoomProjection(ctx, projection.Room, combat.ActivitySignal, projection.Activity); err != nil {
			return err
		}
	}
	return quests.AcknowledgeProjection(ctx, s.Store.DB(), projection, s.questHost)
}

func (s *Service) reconcileQuestRooms(ctx context.Context, rooms []string) error {
	return repairRoomProjections(ctx, rooms, time.Second, func(ctx context.Context, rooms []string) ([]quests.RoomProjection, error) {
		return quests.PendingProjections(ctx, s.Store.DB(), rooms, s.questHost)
	}, s.applyQuestRoomProjection, func(ctx context.Context, projection quests.RoomProjection) error {
		return quests.RetryProjection(ctx, s.Store.DB(), projection, s.questHost)
	})
}

// RunQuestRoomProjection repairs committed updates on the local authority.
// Database work and room signal waits stay outside the simulation tick.
func (s *Service) RunQuestRoomProjection(ctx context.Context, localRooms func() []directory.RoomView, logger *slog.Logger) {
	runRoomProjectionJob(ctx, localRooms, logger, "quest", time.Second, s.reconcileQuestRooms, func(ctx context.Context, rooms []string) error {
		return quests.PruneProjections(ctx, s.Store.DB(), rooms)
	})
}
