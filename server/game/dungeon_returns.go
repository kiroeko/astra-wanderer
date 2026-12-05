package game

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/scene"
	"github.com/kiroeko/astra-wanderer/server/platform/application/jobs"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

var errDungeonReturnPending = &httpapi.HTTPError{Status: http.StatusServiceUnavailable, Code: "dungeon_return_pending",
	Message: "your return to the world is still being prepared"}
var errDungeonReturnSuperseded = errors.New("the character has continued in another room")

// Commit the return before removing the seat. A different room host can
// finish an admitted return if the original authority expires.
func (s *Service) stageDungeonReturn(ctx context.Context, room string, caller identity.Identity, character string,
	save PlayerSave) (scene.DungeonReturn, error) {
	receipt := scene.DungeonReturn{Source: room, Account: caller.ID, Character: character, Session: caller.SessionID,
		World: save.WorldID, Mode: save.WorldMode, Owner: caller.ID}
	err := s.Exploration.WithMember(room, caller, character, func(seat ExplorationSeat) error {
		observation := seat.Observation()
		activity, found := s.activity(observation.Mode)
		if observation.Personal || !found || activity.Dungeon == nil || save.ProtagonistID != character {
			return identity.ErrForbidden
		}
		_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
			if _, err := seat.LockCharacter(ctx, tx); err != nil {
				return struct{}{}, err
			}
			origin, err := scene.ReadDungeonOrigin(ctx, tx, room, character, caller.ID, caller.SessionID)
			if err != nil && !postgres.IsMissing(err) {
				return struct{}{}, err
			}
			if origin.World != "" {
				prior, err := scene.ReadMainWorld(ctx, tx, origin.Owner, origin.World)
				if err != nil && !postgres.IsMissing(err) {
					return struct{}{}, err
				}
				if err == nil {
					receipt.World, receipt.Mode, receipt.Owner = prior.ID, prior.Mode, origin.Owner
				}
			}
			landing, err := s.landings().PersonalSafeLanding(ctx, tx, receipt.World, receipt.Owner, caller.ID)
			if err != nil {
				return struct{}{}, err
			}
			receipt.Landing = landing
			return struct{}{}, scene.StageDungeonReturnTx(ctx, tx, receipt)
		})
		return err
	})
	if err != nil {
		return receipt, err
	}
	return scene.ReadDungeonReturn(ctx, s.Store.DB(), room, caller, character)
}

func (s *Service) resumeDungeonReturn(ctx context.Context, receipt scene.DungeonReturn) (admission.Grant, error) {
	caller := receipt.Caller()
	if err := s.ActivityRooms.LeaveActivity(ctx, receipt.Source, caller, receipt.Character); err != nil {
		return admission.Grant{}, err
	}
	held, err := s.ActivityRooms.CharacterRoom(ctx, receipt.Character)
	if err != nil && !dungeonRoomMissing(err) {
		return admission.Grant{}, err
	}
	if held.ID == receipt.Source {
		return admission.Grant{}, errDungeonReturnPending
	}
	if held.ID != "" && (!held.Personal || held.Owner != receipt.Owner || held.WorldID != receipt.World || held.Mode != receipt.Landing.Mode) {
		// The player already resumed somewhere else. A delayed return must
		// never move them out of a newer activity or a different saved map.
		return admission.Grant{}, errors.Join(errDungeonReturnSuperseded, identity.ErrForbidden)
	}
	grant, err := s.admitDungeonReturn(ctx, receipt, held.ID != "")
	if receipt.Owner != caller.ID && dungeonReturnFallsBack(err) && held.ID == "" {
		current, locate := s.ActivityRooms.CharacterRoom(ctx, receipt.Character)
		if locate != nil && !dungeonRoomMissing(locate) {
			return admission.Grant{}, locate
		}
		if current.ID != "" {
			if current.WorldID != receipt.World || current.Mode != receipt.Landing.Mode {
				return admission.Grant{}, errors.Join(errDungeonReturnSuperseded, identity.ErrForbidden)
			}
			grant, err = s.admitDungeonReturn(ctx, receipt, true)
		} else {
			receipt, err = s.redirectDungeonReturn(ctx, receipt)
			if err != nil {
				return admission.Grant{}, err
			}
			grant, err = s.admitDungeonReturn(ctx, receipt, false)
		}
	}
	if err != nil {
		return admission.Grant{}, err
	}
	return grant, scene.RecordDungeonReturnTicket(ctx, s.Store.DB(), receipt, grant.Room.ID)
}

func (s *Service) admitDungeonReturn(ctx context.Context, receipt scene.DungeonReturn, held bool) (admission.Grant, error) {
	caller := receipt.Caller()
	if receipt.Owner != caller.ID && !held {
		if err := admission.RequireOwnerForContinuingVisit(ctx, s.Store.DB(), receipt.World, receipt.Owner); err != nil {
			return admission.Grant{}, err
		}
		_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
			if err := identity.LockGameSession(ctx, tx, caller); err != nil {
				return struct{}{}, err
			}
			prior, err := scene.ReadDungeonOrigin(ctx, tx, receipt.Source, receipt.Character, receipt.Account, receipt.Session)
			if err != nil {
				return struct{}{}, err
			}
			return struct{}{}, admission.ReauthorizeActivityVisitTx(ctx, tx, prior, receipt.Character, caller.ID, caller.SessionID)
		})
		if err != nil {
			return admission.Grant{}, err
		}
	}
	if receipt.Owner != caller.ID {
		return s.ResumeVisitAt(ctx, caller, receipt.Character, receipt.World, receipt.Landing.Mode, receipt.Landing.Position)
	}
	return s.VisitSavedWorldAt(ctx, caller, receipt.Character, receipt.World, receipt.Landing.Mode, receipt.Landing.Position)
}

func (s *Service) redirectDungeonReturn(ctx context.Context, receipt scene.DungeonReturn) (scene.DungeonReturn, error) {
	save, err := readPlayerSave(ctx, s.Store.DB(), receipt.Account)
	if err != nil {
		return scene.DungeonReturn{}, err
	}
	landing, err := s.landings().PersonalSafeLanding(ctx, s.Store.DB(), save.WorldID, receipt.Account, receipt.Account)
	if err != nil {
		return scene.DungeonReturn{}, err
	}
	err = scene.RedirectDungeonReturn(ctx, s.Store.DB(), receipt, save.WorldID, save.WorldMode, landing)
	if err != nil {
		return scene.DungeonReturn{}, err
	}
	return scene.ReadDungeonReturn(ctx, s.Store.DB(), receipt.Source, receipt.Caller(), receipt.Character)
}

func (s *Service) RunDungeonReturns(ctx context.Context, node string, logger *slog.Logger) {
	jobs.Periodic(ctx, 500*time.Millisecond, 4*time.Second, nil, func(work context.Context) {
		returns, err := scene.PollDungeonReturns(work, s.Store.DB(), node)
		if err != nil && work.Err() == nil {
			logger.Warn("Could not read pending dungeon returns", "error", err)
		}
		for _, receipt := range returns {
			if work.Err() != nil {
				return
			}
			if _, err := s.resumeDungeonReturn(work, receipt); errors.Is(err, errDungeonReturnSuperseded) {
				// Another valid room or a superseded session owns this seat.
				_ = scene.DiscardDungeonReturn(work, s.Store.DB(), receipt)
			} else if err != nil {
				logger.Debug("Dungeon world return deferred", "room", receipt.Source, "error", err)
			}
		}
	})
}

func (s *Service) PruneDungeonReturns(ctx context.Context) error {
	return scene.PruneDungeonReturns(ctx, s.Store.DB())
}
