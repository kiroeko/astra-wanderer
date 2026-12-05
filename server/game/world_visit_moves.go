package game

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/scene"
	"github.com/kiroeko/astra-wanderer/server/platform/application/jobs"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

var errVisitSource = &httpapi.HTTPError{Status: http.StatusConflict, Code: "world_visit_source_required",
	Message: "enter a permanent world before changing visits"}
var errVisitMoving = &httpapi.HTTPError{Status: http.StatusServiceUnavailable, Code: "world_visit_pending",
	Message: "the visit is being prepared"}

func (s *Service) visitSource(ctx context.Context, tx *sql.Tx, user identity.Identity, character string) (admission.WorldSeat, error) {
	seat, err := admission.ReadEnteredVisitSeatTx(ctx, tx, user.ID, character, user.SessionID)
	if postgres.IsMissing(err) {
		return seat, errVisitSource
	}
	if err != nil {
		return seat, err
	}
	if s.enabledHomes[seat.Mode] {
		if _, err := s.homeLandingAt(ctx, tx, seat.World, seat.Owner, seat.Mode, ""); err != nil {
			return seat, err
		}
	} else {
		world, err := scene.ReadMainWorld(ctx, tx, seat.Owner, seat.World)
		if postgres.IsMissing(err) || err == nil && !s.landings().InMainWorld(world.Mode, seat.Mode) {
			return seat, errVisitSource
		}
		if err != nil {
			return seat, err
		}
	}
	quests, err := quests.ReadCursors(ctx, tx, user.ID)
	if err == nil {
		if active, entered := s.quests.Entered(quests); entered && active.RestrictsActivity() {
			err = errVisitSource
		}
	}
	return seat, err
}

func (s *Service) QueueApprovedWorldVisitTx(ctx context.Context, tx *sql.Tx, world, account, session string) error {
	user := identity.Identity{Account: identity.Account{ID: account}, SessionID: session, Scope: "game"}
	_, err := s.stageWorldVisitTx(ctx, tx, user, world, false)
	return err
}

func (s *Service) stageWorldVisitTx(ctx context.Context, tx *sql.Tx, user identity.Identity, world string, returning bool) (scene.VisitMove, error) {
	if err := identity.LockGameSession(ctx, tx, user); err != nil {
		return scene.VisitMove{}, err
	}
	var anchor string
	if err := tx.QueryRowContext(ctx, `SELECT protagonist_id FROM player_saves WHERE account_id=$1 FOR NO KEY UPDATE`, user.ID).Scan(&anchor); err != nil {
		return scene.VisitMove{}, err
	}
	save, err := readPlayerSave(ctx, tx, user.ID)
	if err != nil {
		return scene.VisitMove{}, err
	}
	origin := s.availableVisitOrigin(save)
	if returning {
		world = save.WorldID
		if origin != nil {
			world = origin.World
		}
	}
	previous, err := scene.RecentVisit(ctx, tx, user)
	if err == nil {
		sameRequest := previous.World == world && previous.Returning == returning || !returning && previous.RedirectedFrom == world
		if sameRequest && !previous.Arrived && (previous.Grant == nil || previous.Grant.ExpiresAt.After(time.Now())) {
			return previous, nil
		}
		if previous.Grant == nil && !previous.Arrived {
			return scene.VisitMove{}, errVisitMoving
		}
	} else if !postgres.IsMissing(err) {
		return scene.VisitMove{}, err
	}
	seat, err := s.visitSource(ctx, tx, user, anchor)
	if err != nil {
		return scene.VisitMove{}, err
	}
	if seat.World == world || returning && save.visitOrigin == nil && (seat.Owner != user.ID || !s.enabledHomes[seat.Mode]) {
		return scene.VisitMove{}, errVisitSource
	}
	var owner, mode string
	if err := tx.QueryRowContext(ctx, `SELECT owner_id,mode_key FROM world_states WHERE id=$1 AND personal AND NOT temporary`, world).
		Scan(&owner, &mode); err != nil {
		return scene.VisitMove{}, err
	}
	if returning && owner != user.ID {
		return scene.VisitMove{}, identity.ErrForbidden
	}
	if err := s.requireVisitTarget(ctx, tx, user, world, owner, mode); err != nil {
		return scene.VisitMove{}, err
	}
	target, err := s.defaultVisitLanding(ctx, tx, world, owner, mode, user, save)
	if err != nil {
		return scene.VisitMove{}, err
	}
	if returning && origin != nil {
		clear, err := s.landings().LandingClear(ctx, tx, world, origin.Mode, origin.Position)
		if err != nil {
			return scene.VisitMove{}, err
		}
		if clear {
			target = origin.Landing
		}
	}
	return scene.StageVisitTx(ctx, tx, scene.VisitMove{
		Account: user.ID, Session: user.SessionID, Character: anchor, World: world, Source: seat, Target: target, Returning: returning,
	})
}

func (s *Service) availableVisitOrigin(save PlayerSave) *scene.VisitOrigin {
	origin := save.visitOrigin
	if origin != nil {
		if layout := s.layouts[origin.Mode]; layout != nil && layout.Home && !s.enabledHomes[origin.Mode] {
			return nil
		}
	}
	return origin
}

func (s *Service) requireVisitTarget(ctx context.Context, tx *sql.Tx, user identity.Identity, world, owner, mode string) error {
	if owner == user.ID {
		return nil
	}
	var scope string
	if s.enabledHomes[mode] {
		scope = mode
	}
	if err := admission.RequireVisitEntryTx(ctx, tx, world, user.ID, user.SessionID, scope); err != nil {
		return err
	}
	if scope == "" {
		return admission.RequireOnlineOwner(ctx, tx, owner)
	}
	return nil
}

func (s *Service) defaultVisitLanding(ctx context.Context, db worldStateReader, world, owner, mode string, user identity.Identity,
	save PlayerSave,
) (scene.Landing, error) {
	if s.enabledHomes[mode] {
		character := ""
		if owner == user.ID {
			character = save.ProtagonistID
		}
		return s.homeLandingAt(ctx, db, world, owner, mode, character)
	}
	target, err := scene.ReadMainWorld(ctx, db, owner, world)
	if err != nil {
		return scene.Landing{}, err
	}
	return s.landings().SafeWorldLanding(ctx, db, target)
}

func (s *Service) currentWorldVisit(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	move, err := scene.CurrentVisit(r.Context(), s.Store.DB(), user)
	if postgres.IsMissing(err) {
		return postgres.ErrNotFound
	}
	if err != nil {
		return err
	}
	grant, err := s.runVisitMove(r.Context(), move.ID, user.SessionID)
	return httpjson.OK(w, grant, err)
}

func (s *Service) continueWorldPassage(ctx context.Context, user identity.Identity, save PlayerSave) (admission.Grant, error) {
	if save.dungeonRoom != "" {
		receipt, err := scene.ReadDungeonReturn(ctx, s.Store.DB(), save.dungeonRoom, user, save.ProtagonistID)
		if err == nil && !receipt.Arrived {
			return s.resumeDungeonReturnRequest(ctx, receipt)
		}
		if err != nil && !postgres.IsMissing(err) {
			return admission.Grant{}, err
		}
	}
	move, err := scene.PendingVisitID(ctx, s.Store.DB(), user)
	if err != nil {
		return admission.Grant{}, err
	}
	return s.runVisitMove(ctx, move, user.SessionID)
}

func (s *Service) runVisitMove(ctx context.Context, id, session string) (admission.Grant, error) {
	move, err := scene.LeaseVisit(ctx, s.Store.DB(), id, session)
	if postgres.IsMissing(err) {
		move, err = scene.ReplayVisitTicket(ctx, s.Store.DB(), id, session)
		if postgres.IsMissing(err) {
			err = errVisitMoving
		}
		if err == nil {
			return s.replayVisitGrant(ctx, move)
		}
	}
	if err != nil {
		return admission.Grant{}, err
	}
	user := identity.Identity{Account: identity.Account{ID: move.Account}, SessionID: move.Session, Scope: "game"}
	if !move.Released {
		if !move.Returning {
			_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
				var owner string
				if err := tx.QueryRowContext(ctx, `SELECT owner_id FROM world_states WHERE id=$1`, move.World).Scan(&owner); err != nil {
					return struct{}{}, err
				}
				return struct{}{}, s.requireVisitTarget(ctx, tx, user, move.World, owner, move.Target.Mode)
			})
			if err != nil {
				return admission.Grant{}, s.finishDeniedVisit(ctx, move, err)
			}
		}
		if err := s.DepartEnteredWorld(ctx, user, move.Character, move.Source); err != nil {
			return admission.Grant{}, err
		}
		if err := s.recordVisitDeparture(ctx, move); err != nil {
			return admission.Grant{}, err
		}
	}
	grant, err := s.VisitSavedWorldAt(ctx, user, move.Character, move.World, move.Target.Mode, move.Target.Position)
	if !move.Returning && visitDenied(err) {
		move, err = s.redirectReleasedVisit(ctx, user, move)
		if err != nil {
			return admission.Grant{}, err
		}
		grant, err = s.VisitSavedWorldAt(ctx, user, move.Character, move.World, move.Target.Mode, move.Target.Position)
	}
	if err != nil {
		return admission.Grant{}, err
	}
	if err := scene.PublishVisitTicket(ctx, s.Store.DB(), move, grant); err != nil {
		return admission.Grant{}, err
	}
	move.Grant = &grant
	return s.replayVisitGrant(ctx, move)
}

func (s *Service) replayVisitGrant(ctx context.Context, move scene.VisitMove) (admission.Grant, error) {
	if move.Arrived || move.Returning {
		return *move.Grant, nil
	}
	user := identity.Identity{Account: identity.Account{ID: move.Account}, SessionID: move.Session, Scope: "game"}
	current, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (scene.VisitMove, error) {
		if err := identity.LockGameSession(ctx, tx, user); err != nil {
			return scene.VisitMove{}, err
		}
		current, err := scene.CurrentVisit(ctx, tx, user)
		if err != nil || current.ID != move.ID || current.Grant == nil || current.Arrived || current.Returning {
			return current, err
		}
		allowed, err := admission.VisitReservationAuthorizedTx(ctx, tx, current.Account, current.World,
			current.Grant.Room.ID, current.Character, current.Session)
		if err != nil || allowed {
			return current, err
		}
		return s.redirectReleasedVisitTx(ctx, tx, user, current)
	})
	if err != nil {
		return admission.Grant{}, err
	}
	if current.ID != move.ID {
		return admission.Grant{}, errVisitMoving
	}
	if current.Grant != nil {
		return *current.Grant, nil
	}
	if current.Returning {
		return s.runVisitMove(ctx, current.ID, current.Session)
	}
	return admission.Grant{}, errVisitMoving
}

func visitDenied(err error) bool {
	return errors.Is(err, admission.ErrWorldOwnerOffline) || errors.Is(err, admission.ErrForbidden) ||
		errors.Is(err, admission.ErrVisitsClosed) || errors.Is(err, identity.ErrForbidden)
}

func (s *Service) finishDeniedVisit(ctx context.Context, move scene.VisitMove, cause error) error {
	if !visitDenied(cause) {
		return cause
	}
	err := scene.DiscardUnreleasedVisit(ctx, s.Store.DB(), move)
	return errors.Join(cause, err)
}

func (s *Service) redirectReleasedVisit(ctx context.Context, user identity.Identity, move scene.VisitMove) (scene.VisitMove, error) {
	return postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (scene.VisitMove, error) {
		if err := identity.LockGameSession(ctx, tx, user); err != nil {
			return scene.VisitMove{}, err
		}
		return s.redirectReleasedVisitTx(ctx, tx, user, move)
	})
}

func (s *Service) redirectReleasedVisitTx(ctx context.Context, tx *sql.Tx, user identity.Identity, move scene.VisitMove) (scene.VisitMove, error) {
	save, err := readPlayerSave(ctx, tx, user.ID)
	if err != nil {
		return scene.VisitMove{}, err
	}
	world, landing, err := s.visitReturnLanding(ctx, tx, user, save)
	if err != nil {
		return scene.VisitMove{}, err
	}
	redirected, err := scene.RedirectReleasedVisitTx(ctx, tx, move, user.SessionID, world, landing)
	if err != nil {
		return scene.VisitMove{}, err
	}
	return redirected, s.writeVisitReturn(ctx, tx, user.ID, world, landing)
}

func (s *Service) recordVisitDeparture(ctx context.Context, move scene.VisitMove) error {
	_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
		var targetOwner string
		if err := tx.QueryRowContext(ctx, `SELECT owner_id FROM world_states WHERE id=$1`, move.World).Scan(&targetOwner); err != nil {
			return struct{}{}, err
		}
		if move.Source.Owner == move.Account && targetOwner != move.Account && !move.Returning {
			save, err := readPlayerSave(ctx, tx, move.Account)
			if err != nil {
				return struct{}{}, err
			}
			position := save.Position
			if s.enabledHomes[move.Source.Mode] {
				position = scene.MapStart(s.layouts[move.Source.Mode])
			}
			err = tx.QueryRowContext(ctx, `SELECT x,y,z FROM personal_world_positions WHERE world_id=$1 AND mode_key=$2 AND character_id=$3`,
				move.Source.World, move.Source.Mode, save.ProtagonistID).Scan(&position.X, &position.Y, &position.Z)
			if err != nil && !postgres.IsMissing(err) {
				return struct{}{}, err
			}
			origin := scene.VisitOrigin{Landing: scene.Landing{Mode: move.Source.Mode, Position: position}, World: move.Source.World}
			if err := scene.RecordVisitOriginTx(ctx, tx, move.Account, origin); err != nil {
				return struct{}{}, err
			}
		} else if targetOwner == move.Account {
			if err := s.writeVisitReturn(ctx, tx, move.Account, move.World, move.Target); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, scene.MarkVisitReleasedTx(ctx, tx, move)
	})
	return err
}

func (s *Service) writeVisitReturn(ctx context.Context, tx *sql.Tx, account, world string, target scene.Landing) error {
	return scene.StageVisitReturnTx(ctx, tx, account, world, target, s.enabledHomes[target.Mode])
}

func (s *Service) chooseVisitReturn(ctx context.Context, user identity.Identity, save PlayerSave) (PlayerSave, error) {
	if save.visitOrigin == nil {
		return save, nil
	}
	return postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (PlayerSave, error) {
		if err := identity.LockGameSession(ctx, tx, user); err != nil {
			return PlayerSave{}, err
		}
		if _, err := admission.ReadEnteredVisitSeatTx(ctx, tx, user.ID, save.ProtagonistID, user.SessionID); !postgres.IsMissing(err) {
			if err == nil {
				err = errVisitMoving
			}
			return PlayerSave{}, err
		}
		if _, err := scene.PendingVisitID(ctx, tx, user); !postgres.IsMissing(err) {
			if err == nil {
				err = errVisitMoving
			}
			return PlayerSave{}, err
		}
		world, target, err := s.visitReturnLanding(ctx, tx, user, save)
		if err != nil {
			return PlayerSave{}, err
		}
		if err := s.writeVisitReturn(ctx, tx, user.ID, world, target); err != nil {
			return PlayerSave{}, err
		}
		return readPlayerSave(ctx, tx, user.ID)
	})
}

func (s *Service) visitReturnLanding(ctx context.Context, db scene.Reader, user identity.Identity, save PlayerSave) (string, scene.Landing, error) {
	if origin := s.availableVisitOrigin(save); origin != nil {
		clear, err := s.landings().LandingClear(ctx, db, origin.World, origin.Mode, origin.Position)
		if err != nil || clear {
			return origin.World, origin.Landing, err
		}
		if s.enabledHomes[origin.Mode] {
			landing, err := s.defaultVisitLanding(ctx, db, origin.World, user.ID, origin.Mode, user, save)
			return origin.World, landing, err
		}
	}
	landing, err := s.landings().PersonalSafeLanding(ctx, db, save.WorldID, user.ID, user.ID)
	return save.WorldID, landing, err
}

func (s *Service) RunWorldVisitMoves(ctx context.Context, logger *slog.Logger) {
	jobs.Periodic(ctx, 400*time.Millisecond, 5*time.Second, nil, func(work context.Context) {
		pending, err := scene.DueVisits(work, s.Store.DB())
		if err != nil {
			return
		}
		for _, move := range pending {
			if _, err := s.runVisitMove(work, move.ID, move.Session); err != nil && !errors.Is(err, errVisitMoving) && work.Err() == nil {
				logger.Warn("World visit movement deferred", "visit", move.ID, "error", err)
			}
		}
	})
}
