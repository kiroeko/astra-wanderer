package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

// Writers serialize against the save and apply any previous projection before
// staging a replacement. The revision also fences stale vitals checkpoints.
func storeFormationProjection(ctx context.Context, tx *sql.Tx, room, account string, revision uint64, signal string, command any) (formations.RoomProjection, error) {
	if err := formations.StoreRevisionTx(ctx, tx, account, revision); err != nil {
		return formations.RoomProjection{}, err
	}
	return formations.QueueProjectionTx(ctx, tx, room, account, revision, signal, command)
}

func (s *Service) applyFormationProjection(ctx context.Context, db formations.ProjectionStore, projection formations.RoomProjection) error {
	if projection.Revision == 0 {
		return nil
	}
	if projection.Signal == combat.CharacterEffectSignal {
		var command combat.CharacterEffectCommand
		if err := json.Unmarshal(projection.Payload, &command); err != nil {
			return err
		}
		command.Buffs = combat.BuffTimeRemaining(command.Buffs, time.Now())
		payload, err := json.Marshal(command)
		if err != nil {
			return err
		}
		projection.Payload = payload
	}
	if err := s.deliverRoomProjection(ctx, projection.Room, projection.Signal, projection.Payload); err != nil {
		return err
	}
	return formations.AcknowledgeProjection(ctx, db, projection, s.questHost)
}

func (s *Service) syncFormationProjection(ctx context.Context, db formations.ProjectionStore, room, account string) error {
	projection, err := formations.PendingProjection(ctx, db, room, account, s.questHost)
	if err != nil {
		return err
	}
	return s.applyFormationProjection(ctx, db, projection)
}

// SyncFormationBeforePassage runs under the live seat's transition guard. The
// destination must capture the committed health before copying live vitals.
func (s *Service) SyncFormationBeforePassage(ctx context.Context, room, account string) error {
	return s.syncFormationProjection(ctx, s.Store.DB(), room, account)
}

func (s *Service) RunFormationRoomProjection(ctx context.Context, localRooms func() []directory.RoomView, logger *slog.Logger) {
	db := s.Store.DB()
	repair := func(ctx context.Context, rooms []string) error {
		return repairRoomProjections(ctx, rooms, 500*time.Millisecond, func(ctx context.Context, rooms []string) ([]formations.RoomProjection, error) {
			return formations.PendingProjections(ctx, db, rooms, s.questHost)
		}, func(ctx context.Context, projection formations.RoomProjection) error {
			return s.applyFormationProjection(ctx, db, projection)
		}, func(ctx context.Context, projection formations.RoomProjection) error {
			return formations.RetryProjection(ctx, db, projection, s.questHost)
		})
	}
	runRoomProjectionJob(ctx, localRooms, logger, "formation", 500*time.Millisecond, repair, func(ctx context.Context, rooms []string) error {
		return formations.PruneProjections(ctx, db, rooms)
	})
}
