package game

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/application/jobs"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func dungeonRunFromActor(actor netcode.ActorState) *combat.DungeonProgress {
	var progress combat.FormationProgress
	if json.Unmarshal(actor.SeatData, &progress) != nil {
		return nil
	}
	return progress.Dungeon
}

// RunDungeonLifecycle finishes temporary rooms through the normal host-owned
// transfer and checkpoint paths. SQL and destination placement stay off tick.
func (s *Service) RunDungeonLifecycle(ctx context.Context, localRooms func() []directory.RoomView, logger *slog.Logger) {
	jobs.Periodic(ctx, 250*time.Millisecond, 4*time.Second, nil, func(work context.Context) {
		for _, room := range localRooms() {
			if work.Err() != nil {
				return
			}
			activity, found := s.activity(room.Mode)
			if !found || activity.Dungeon == nil || room.Personal {
				continue
			}
			if err := s.finishDungeonRoom(work, room, activity, time.Now()); err != nil &&
				!errors.Is(err, postgres.ErrNotFound) && !errors.Is(err, netcode.ErrRoomClosed) && work.Err() == nil {
				logger.Warn("Dungeon return deferred", "room", room.ID, "error", err)
			}
		}
	})
}

func (s *Service) finishDungeonRoom(ctx context.Context, room directory.RoomView, activity Activity, at time.Time) error {
	instance, err := s.ActivityRooms.LocalActivity(room.ID)
	if err != nil {
		return err
	}
	ending := false
	for _, member := range instance.Members {
		if run := dungeonRunFromActor(member.Actor); run != nil && run.Phase == combat.DungeonReturning {
			ending = true
			break
		}
	}
	if deadline := activity.Dungeon.Schedule.CloseAt(); !deadline.IsZero() && !at.Before(deadline) && !ending {
		if _, err := s.SignalRoom(ctx, room.ID, combat.DungeonReturnSignal, []byte("activity_closed")); err != nil {
			return err
		}
		ending = true
	}
	if !ending && (len(instance.Members) != 0 || instance.EntryDeadline.IsZero() || at.Before(instance.EntryDeadline)) {
		return nil
	}
	var failures []error
	// Visitors can still return through a connected owner's permission while
	// the owner is moving back from the same instance.
	for _, owner := range []bool{false, true} {
		for _, member := range instance.Members {
			if !member.Connected || (member.Account == room.Owner) != owner {
				continue
			}
			if err := s.returnDungeonMember(ctx, room, activity, member); err != nil &&
				!errors.Is(err, identity.ErrForbidden) && !errors.Is(err, identity.ErrUnauthorized) && !postgres.IsMissing(err) {
				failures = append(failures, err)
			}
		}
	}
	if err := errors.Join(failures...); err != nil {
		return err
	}
	err = s.ActivityRooms.CloseActivity(ctx, room.ID)
	if err != nil && !errors.Is(err, postgres.ErrNotFound) && !errors.Is(err, netcode.ErrRoomClosed) {
		return err
	}
	if room.ParentRoom != "" {
		_, err = s.Store.DB().ExecContext(ctx, `UPDATE dungeon_parties SET ended_at=statement_timestamp()
			WHERE activity_room=$1 AND ended_at IS NULL`, room.ID)
		return err
	}
	return nil
}

func (s *Service) returnDungeonMember(ctx context.Context, room directory.RoomView, activity Activity, member admission.ActivitySeat) error {
	caller := identity.Identity{Account: identity.Account{ID: member.Account}, SessionID: member.Session, Scope: "game"}
	if room.ParentRoom != "" {
		party, err := readDungeonPartyForRoom(ctx, s.Store.DB(), room.ID, caller.ID)
		if err != nil && !errors.Is(err, postgres.ErrNotFound) {
			return err
		}
		if entrance, found := activity.Dungeon.Entrance(party.Entrance); found && party.member(caller.ID).Character == member.Character {
			_, err = s.transferDungeonReturn(ctx, caller, party, member.Character, entrance)
			if !dungeonReturnFallsBack(err) {
				return err
			}
		}
	}
	save, err := readPlayerSave(ctx, s.Store.DB(), caller.ID)
	if err != nil {
		return err
	}
	if save.ProtagonistID != member.Character {
		return identity.ErrForbidden
	}
	if err := s.ActivityRooms.LeaveActivity(ctx, room.ID, caller, member.Character); err != nil {
		return err
	}
	_, err = s.OpenOwnedWorld(ctx, caller, member.Character, save.WorldMode)
	return err
}
