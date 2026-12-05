package game

import (
	"context"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
)

func (s *Service) PruneDungeonParties(ctx context.Context) error {
	if s.ActivityRooms == nil {
		return nil
	}
	db := s.Store.DB()
	if err := dungeons.PruneEntryReservations(ctx, db); err != nil {
		return err
	}
	at := time.Now()
	for _, activity := range s.activities {
		if activity.Dungeon == nil || activity.Dungeon.Schedule.Allows(at) {
			continue
		}
		if err := dungeons.EndUnstartedParties(ctx, db, activity.Key); err != nil {
			return err
		}
	}
	instances, err := dungeons.ClaimPartyChecks(ctx, db)
	if err != nil {
		return err
	}
	for _, instance := range instances {
		if instance.Room != "" {
			live, err := s.ActivityRooms.ActivityAlive(ctx, instance.Room)
			if err != nil {
				return err
			}
			if live {
				continue
			}
		}
		if err := dungeons.EndExpiredParty(ctx, db, instance); err != nil {
			return err
		}
	}
	return nil
}
