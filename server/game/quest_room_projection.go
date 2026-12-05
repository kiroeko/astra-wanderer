package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/platform/application/jobs"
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
		_, err := s.SignalRoom(ctx, projection.Room, combat.ActivitySignal, projection.Activity)
		// A logical seat that has left cannot consume this update. A newly
		// admitted seat gets its policy from the saved quest cursor.
		if err != nil && !errors.Is(err, netcode.ErrSignalRejected) {
			return err
		}
	}
	return quests.AcknowledgeProjection(ctx, s.Store.DB(), projection, s.questHost)
}

func (s *Service) reconcileQuestRooms(ctx context.Context, rooms []string) error {
	if len(rooms) == 0 {
		return nil
	}
	pending, err := quests.PendingProjections(ctx, s.Store.DB(), rooms, s.questHost)
	if err != nil {
		return err
	}
	var failures []error
	for _, projection := range pending {
		if ctx.Err() != nil {
			break
		}
		work, cancel := context.WithTimeout(ctx, time.Second)
		err := s.applyQuestRoomProjection(work, projection)
		cancel()
		if err == nil {
			continue
		}
		retryErr := quests.RetryProjection(ctx, s.Store.DB(), projection, s.questHost)
		failures = append(failures, fmt.Errorf("quest projection for room %s: %w", projection.Room, errors.Join(err, retryErr)))
	}
	return errors.Join(failures...)
}

// RunQuestRoomProjection repairs committed updates on the local authority.
// Database work and room signal waits stay outside the simulation tick.
func (s *Service) RunQuestRoomProjection(ctx context.Context, localRooms func() []directory.RoomView, logger *slog.Logger) {
	var nextPrune time.Time
	jobs.Periodic(ctx, time.Second, 3*time.Second, nil, func(work context.Context) {
		local := localRooms()
		rooms := make([]string, 0, len(local))
		for _, room := range local {
			rooms = append(rooms, room.ID)
		}
		if err := s.reconcileQuestRooms(work, rooms); err != nil && ctx.Err() == nil {
			logger.Warn("Quest room projections delayed", "error", err)
		}
		if now := time.Now(); !now.Before(nextPrune) && work.Err() == nil {
			nextPrune = now.Add(time.Minute)
			if err := quests.PruneProjections(work, s.Store.DB(), rooms); err != nil && ctx.Err() == nil {
				logger.Warn("Quest room projection cleanup delayed", "error", err)
			}
		}
	})
}
