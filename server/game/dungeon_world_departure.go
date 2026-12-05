package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/game/scene"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type dungeonWorldDeparture struct {
	caller identity.Identity
	anchor string
	seat   admission.WorldSeat
}

func (s *Service) PrepareDungeonReservation(ctx context.Context, room directory.RoomView, members []admission.Member,
	matchBatch string) (admission.ReservationPreparation, error) {
	activity, found := s.activity(room.Mode)
	if !found || activity.Dungeon == nil || room.ParentRoom != "" {
		return admission.ReservationPreparation{}, nil
	}
	db, token := s.Store.DB(), rand.Text()
	accounts := make([]string, len(members))
	for i, member := range members {
		accounts[i] = member.Account
	}
	slices.Sort(accounts)
	if len(slices.Compact(accounts)) != len(members) {
		return admission.ReservationPreparation{}, postgres.ErrInvalid
	}
	_, err := postgres.InTx(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		if err := scene.LockActivityAccountsTx(ctx, tx, accounts...); err != nil {
			return struct{}{}, err
		}
		at := time.Now()
		if !activity.Dungeon.Schedule.Allows(at) && matchBatch == "" {
			return struct{}{}, errDungeonClosed
		}
		for _, account := range accounts {
			if err := s.checkDungeonMember(ctx, tx, activity, account, at); err != nil {
				return struct{}{}, err
			}
			if err := s.requireDungeonSlotAvailableTx(ctx, tx, account, room.ID, matchBatch); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, dungeons.BeginEntryReservationTx(ctx, tx, room.ID, token, accounts)
	})
	if err != nil {
		return admission.ReservationPreparation{}, err
	}
	preparation := admission.ReservationPreparation{
		Complete: func(ctx context.Context, tx *sql.Tx) error {
			if err := scene.LockActivityAccountsTx(ctx, tx, accounts...); err != nil {
				return err
			}
			return dungeons.FinishEntryReservationTx(ctx, tx, room.ID, token, accounts)
		},
		Release: func() {
			work, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			if err := dungeons.ReleaseEntryReservation(work, db, room.ID, token, accounts); err != nil {
				slog.Warn("Could not release dungeon entry reservation", "room", room.ID, "error", err)
			}
		},
	}
	return preparation, s.prepareDungeonWorldDeparture(ctx, room, activity, members)
}

// At solo placement or accepted matchmaking, record the real source before
// relinquishing its seat. The room's departure checkpoint commits the actual
// safe position and character health before the destination can admit it.
func (s *Service) prepareDungeonWorldDeparture(ctx context.Context, room directory.RoomView, activity Activity, members []admission.Member) error {
	if s.DepartEnteredWorld == nil {
		return nil
	}
	var departures []dungeonWorldDeparture
	for _, member := range members {
		if member.RoomAccess == nil || member.RoomAccess.Session == "" {
			return identity.ErrForbidden
		}
		caller := identity.Identity{Account: identity.Account{ID: member.Account}, SessionID: member.RoomAccess.Session, Scope: "game"}
		active, err := s.ActivityRooms.CharacterRoom(ctx, member.Character)
		if err != nil && !dungeonRoomMissing(err) {
			return err
		}
		if active.ID == room.ID {
			continue
		}
		if active.ID == "" {
			continue
		}
		if !active.Personal || active.WorldID == "" {
			return postgres.ErrConflict
		}
		seat, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (admission.WorldSeat, error) {
			if err := formations.LockSessionTx(ctx, tx, caller); err != nil {
				return admission.WorldSeat{}, err
			}
			if err := s.checkDungeonMember(ctx, tx, activity, caller.ID, time.Now()); err != nil {
				return admission.WorldSeat{}, err
			}
			if prior, err := scene.ReadDungeonOrigin(ctx, tx, room.ID, member.Character, caller.ID, caller.SessionID); err == nil {
				if prior.Room != active.ID {
					return admission.WorldSeat{}, postgres.ErrConflict
				}
				return prior, nil
			} else if !postgres.IsMissing(err) {
				return admission.WorldSeat{}, err
			}
			source, err := s.visitSource(ctx, tx, caller, member.Character)
			if err != nil {
				return admission.WorldSeat{}, err
			}
			if source.Room != active.ID || source.World != active.WorldID {
				return admission.WorldSeat{}, postgres.ErrConflict
			}
			return source, scene.RecordDungeonOriginTx(ctx, tx, room.ID, member.Character, caller, source)
		})
		if err != nil {
			return err
		}
		departures = append(departures, dungeonWorldDeparture{caller: caller, anchor: member.Character, seat: seat})
	}
	for _, departure := range departures {
		if err := s.DepartEnteredWorld(ctx, departure.caller, departure.anchor, departure.seat); err != nil {
			return err
		}
	}
	return nil
}

func dungeonRoomMissing(err error) bool {
	return errors.Is(err, directory.ErrNotFound) || errors.Is(err, postgres.ErrNotFound) || postgres.IsMissing(err)
}

func (s *Service) resumeAfterDungeon(ctx context.Context, user identity.Identity, save PlayerSave) (PlayerSave, error) {
	held, err := s.ActivityRooms.CharacterRoom(ctx, save.ProtagonistID)
	if err != nil && !dungeonRoomMissing(err) {
		return PlayerSave{}, err
	}
	if held.ID == save.dungeonRoom {
		return PlayerSave{}, errDungeonReturnPending
	}
	return postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (PlayerSave, error) {
		if err := formations.LockSessionTx(ctx, tx, user); err != nil {
			return PlayerSave{}, err
		}
		current, err := readPlayerSave(ctx, tx, user.ID)
		if err != nil || current.dungeonRoom == "" {
			return current, err
		}
		if current.dungeonRoom != save.dungeonRoom {
			return PlayerSave{}, errDungeonReturnPending
		}
		landing, err := s.landings().PersonalSafeLanding(ctx, tx, current.WorldID, user.ID, user.ID)
		if err != nil {
			return PlayerSave{}, err
		}
		if err := s.writeVisitReturn(ctx, tx, user.ID, current.WorldID, landing); err != nil {
			return PlayerSave{}, err
		}
		if err := scene.ClearDungeonBookmarkTx(ctx, tx, user.ID); err != nil {
			return PlayerSave{}, err
		}
		return readPlayerSave(ctx, tx, user.ID)
	})
}
