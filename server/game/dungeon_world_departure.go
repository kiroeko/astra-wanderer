package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/formations"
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

func readDungeonEntryWorld(ctx context.Context, db worldStateReader, activity, character, account, session string) (admission.WorldSeat, error) {
	var origin admission.WorldSeat
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT source FROM dungeon_entry_worlds
		WHERE activity_room=$1 AND character_id=$2 AND account_id=$3 AND session_id=$4`, activity, character, account, session).Scan(&raw)
	if err == nil {
		err = json.Unmarshal(raw, &origin)
	}
	return origin, err
}

// At solo placement or accepted matchmaking, record the real source before
// relinquishing its seat. The room's departure checkpoint commits the actual
// safe position and character health before the destination can admit it.
func (s *Service) PrepareDungeonWorldDeparture(ctx context.Context, room directory.RoomView, members []admission.Member) error {
	activity, found := s.activity(room.Mode)
	if !found || activity.Dungeon == nil || room.ParentRoom != "" || s.DepartEnteredWorld == nil {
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
			if err := s.requireDungeonQuestProgress(ctx, tx, caller.ID); err != nil {
				return admission.WorldSeat{}, err
			}
			if prior, err := readDungeonEntryWorld(ctx, tx, room.ID, member.Character, caller.ID, caller.SessionID); err == nil {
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
			raw, err := json.Marshal(source)
			if err != nil {
				return admission.WorldSeat{}, err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO dungeon_entry_worlds(activity_room,character_id,account_id,session_id,source)
				VALUES($1,$2,$3,$4,$5::jsonb)`, room.ID, member.Character, caller.ID, caller.SessionID, raw)
			return source, err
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
		landing, err := s.personalSafeLanding(ctx, tx, current.WorldID, user.ID, user.ID)
		if err != nil {
			return PlayerSave{}, err
		}
		if err := s.writeVisitReturn(ctx, tx, user.ID, current.WorldID, landing); err != nil {
			return PlayerSave{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE player_saves SET dungeon_room='' WHERE account_id=$1`, user.ID); err != nil {
			return PlayerSave{}, err
		}
		return readPlayerSave(ctx, tx, user.ID)
	})
}
