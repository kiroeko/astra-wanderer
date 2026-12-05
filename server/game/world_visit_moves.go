package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/application/jobs"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

var errVisitSource = &httpapi.HTTPError{Status: http.StatusConflict, Code: "world_visit_source_required",
	Message: "enter a permanent world before changing visits"}
var errVisitMoving = &httpapi.HTTPError{Status: http.StatusServiceUnavailable, Code: "world_visit_pending",
	Message: "the visit is being prepared"}

type visitOrigin struct {
	QuestLanding
	World string `json:"world"`
}

type worldVisitMove struct {
	id, account, session, character, world string
	redirectedFrom                         string
	source                                 admission.WorldSeat
	target                                 QuestLanding
	returning, released, arrived           bool
	grant                                  *admission.Grant
}

const worldVisitMoveFields = `id,account_id,session_id,character_id,target_world,COALESCE(redirected_from,''),source,target,own_return,released,arrived,grant_data`

func scanWorldVisitMove(row interface{ Scan(...any) error }) (worldVisitMove, error) {
	var move worldVisitMove
	var source, target, grant []byte
	err := row.Scan(&move.id, &move.account, &move.session, &move.character, &move.world, &move.redirectedFrom, &source, &target,
		&move.returning, &move.released, &move.arrived, &grant)
	if err != nil {
		return move, err
	}
	err = errors.Join(json.Unmarshal(source, &move.source), json.Unmarshal(target, &move.target))
	if err == nil && len(grant) != 0 {
		err = json.Unmarshal(grant, &move.grant)
	}
	return move, err
}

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
		world, err := readMainWorld(ctx, tx, seat.Owner, seat.World)
		if postgres.IsMissing(err) || err == nil && !s.inMainWorldMap(world.Mode, seat.Mode) {
			return seat, errVisitSource
		}
		if err != nil {
			return seat, err
		}
	}
	quests, err := readQuestCursors(ctx, tx, user.ID)
	if err == nil {
		if active, entered := s.quests.entered(quests); entered && active.restrictsActivity() {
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

func (s *Service) stageWorldVisitTx(ctx context.Context, tx *sql.Tx, user identity.Identity, world string, returning bool) (worldVisitMove, error) {
	if err := identity.LockGameSession(ctx, tx, user); err != nil {
		return worldVisitMove{}, err
	}
	var anchor string
	if err := tx.QueryRowContext(ctx, `SELECT protagonist_id FROM player_saves WHERE account_id=$1 FOR NO KEY UPDATE`, user.ID).Scan(&anchor); err != nil {
		return worldVisitMove{}, err
	}
	save, err := readPlayerSave(ctx, tx, user.ID)
	if err != nil {
		return worldVisitMove{}, err
	}
	origin := s.availableVisitOrigin(save)
	if returning {
		world = save.WorldID
		if origin != nil {
			world = origin.World
		}
	}
	previous, err := scanWorldVisitMove(tx.QueryRowContext(ctx, `SELECT `+worldVisitMoveFields+` FROM player_world_visit_moves
		WHERE account_id=$1 AND session_id=$2 AND expires_at>statement_timestamp()`, user.ID, user.SessionID))
	if err == nil {
		sameRequest := previous.world == world && previous.returning == returning || !returning && previous.redirectedFrom == world
		if sameRequest && !previous.arrived && (previous.grant == nil || previous.grant.ExpiresAt.After(time.Now())) {
			return previous, nil
		}
		if previous.grant == nil && !previous.arrived {
			return worldVisitMove{}, errVisitMoving
		}
	} else if !postgres.IsMissing(err) {
		return worldVisitMove{}, err
	}
	seat, err := s.visitSource(ctx, tx, user, anchor)
	if err != nil {
		return worldVisitMove{}, err
	}
	if seat.World == world || returning && save.visitOrigin == nil && (seat.Owner != user.ID || !s.enabledHomes[seat.Mode]) {
		return worldVisitMove{}, errVisitSource
	}
	var owner, mode string
	if err := tx.QueryRowContext(ctx, `SELECT owner_id,mode_key FROM world_states WHERE id=$1 AND personal AND NOT temporary`, world).
		Scan(&owner, &mode); err != nil {
		return worldVisitMove{}, err
	}
	if returning && owner != user.ID {
		return worldVisitMove{}, identity.ErrForbidden
	}
	if err := s.requireVisitTarget(ctx, tx, user, world, owner, mode); err != nil {
		return worldVisitMove{}, err
	}
	target, err := s.defaultVisitLanding(ctx, tx, world, owner, mode, user, save)
	if err != nil {
		return worldVisitMove{}, err
	}
	if returning && origin != nil {
		clear, err := s.worldLandingClear(ctx, tx, world, origin.Mode, origin.Position)
		if err != nil {
			return worldVisitMove{}, err
		}
		if clear {
			target = origin.QuestLanding
		}
	}
	from, _ := json.Marshal(seat)
	to, _ := json.Marshal(target)
	return scanWorldVisitMove(tx.QueryRowContext(ctx, `INSERT INTO player_world_visit_moves
		(account_id,id,session_id,character_id,source,target_world,target,own_return) VALUES($1,$2,$3,$4,$5::jsonb,$6,$7::jsonb,$8)
		ON CONFLICT (account_id) DO UPDATE SET id=EXCLUDED.id,session_id=EXCLUDED.session_id,character_id=EXCLUDED.character_id,
		source=EXCLUDED.source,target_world=EXCLUDED.target_world,target_room='',redirected_from=NULL,target=EXCLUDED.target,own_return=EXCLUDED.own_return,
		released=FALSE,arrived=FALSE,grant_data=NULL,next_attempt=EXCLUDED.next_attempt,expires_at=EXCLUDED.expires_at
		RETURNING `+worldVisitMoveFields, user.ID, rand.Text(), user.SessionID, anchor, from, world, to, returning))
}

func (s *Service) availableVisitOrigin(save PlayerSave) *visitOrigin {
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
) (QuestLanding, error) {
	if s.enabledHomes[mode] {
		character := ""
		if owner == user.ID {
			character = save.ProtagonistID
		}
		return s.homeLandingAt(ctx, db, world, owner, mode, character)
	}
	target, err := readMainWorld(ctx, db, owner, world)
	if err != nil {
		return QuestLanding{}, err
	}
	return s.safeWorldLanding(ctx, db, target)
}

func (s *Service) currentWorldVisit(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	move, err := scanWorldVisitMove(s.Store.DB().QueryRowContext(r.Context(), `SELECT `+worldVisitMoveFields+` FROM player_world_visit_moves
		WHERE account_id=$1 AND session_id=$2 AND (NOT arrived OR grant_data IS NOT NULL) AND expires_at>statement_timestamp()`, user.ID, user.SessionID))
	if postgres.IsMissing(err) {
		return postgres.ErrNotFound
	}
	if err == nil && move.grant == nil {
		return errVisitMoving
	}
	return httpjson.OK(w, move.grant, err)
}

func (s *Service) continueWorldPassage(ctx context.Context, user identity.Identity, save PlayerSave) (admission.Grant, error) {
	if save.dungeonRoom != "" {
		receipt, err := s.readDungeonReturn(ctx, save.dungeonRoom, user, save.ProtagonistID)
		if err == nil && !receipt.Arrived {
			return s.resumeDungeonReturnRequest(ctx, receipt)
		}
		if err != nil && !postgres.IsMissing(err) {
			return admission.Grant{}, err
		}
	}
	var move string
	err := s.Store.DB().QueryRowContext(ctx, `SELECT id FROM player_world_visit_moves WHERE account_id=$1
		AND session_id=$2 AND NOT arrived AND expires_at>clock_timestamp()`, user.ID, user.SessionID).Scan(&move)
	if err != nil {
		return admission.Grant{}, err
	}
	return s.runVisitMove(ctx, move, user.SessionID)
}

func (s *Service) runVisitMove(ctx context.Context, id, session string) (admission.Grant, error) {
	move, err := scanWorldVisitMove(s.Store.DB().QueryRowContext(ctx, `UPDATE player_world_visit_moves
		SET next_attempt=clock_timestamp()+interval '8 seconds' WHERE id=$1 AND next_attempt<=clock_timestamp()
		AND expires_at>clock_timestamp() AND grant_data IS NULL AND NOT arrived AND session_id=$2 RETURNING `+worldVisitMoveFields, id, session))
	if postgres.IsMissing(err) {
		move, err = scanWorldVisitMove(s.Store.DB().QueryRowContext(ctx, `SELECT `+worldVisitMoveFields+` FROM player_world_visit_moves
			WHERE id=$1 AND grant_data IS NOT NULL AND expires_at>clock_timestamp() AND session_id=$2`, id, session))
		if postgres.IsMissing(err) {
			err = errVisitMoving
		}
		if err == nil {
			return *move.grant, nil
		}
	}
	if err != nil {
		return admission.Grant{}, err
	}
	user := identity.Identity{Account: identity.Account{ID: move.account}, SessionID: move.session, Scope: "game"}
	if !move.released {
		if !move.returning {
			_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
				var owner string
				if err := tx.QueryRowContext(ctx, `SELECT owner_id FROM world_states WHERE id=$1`, move.world).Scan(&owner); err != nil {
					return struct{}{}, err
				}
				return struct{}{}, s.requireVisitTarget(ctx, tx, user, move.world, owner, move.target.Mode)
			})
			if err != nil {
				return admission.Grant{}, s.finishDeniedVisit(ctx, move, err)
			}
		}
		if err := s.DepartEnteredWorld(ctx, user, move.character, move.source); err != nil {
			return admission.Grant{}, err
		}
		if err := s.recordVisitDeparture(ctx, move); err != nil {
			return admission.Grant{}, err
		}
	}
	grant, err := s.VisitSavedWorldAt(ctx, user, move.character, move.world, move.target.Mode, move.target.Position)
	if !move.returning && visitDenied(err) {
		move, err = s.redirectReleasedVisit(ctx, user, move)
		if err != nil {
			return admission.Grant{}, err
		}
		grant, err = s.VisitSavedWorldAt(ctx, user, move.character, move.world, move.target.Mode, move.target.Position)
	}
	if err != nil {
		return admission.Grant{}, err
	}
	raw, _ := json.Marshal(grant)
	_, err = postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
		result, err := tx.ExecContext(ctx, `UPDATE player_world_visit_moves SET grant_data=$2::jsonb,expires_at=$3,target_room=$5
			WHERE id=$1 AND session_id=$4 AND grant_data IS NULL`, move.id, raw, grant.ExpiresAt, move.session, grant.Room.ID)
		if err := postgres.ChangedRevision(result, err); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, inbox.NotifyTx(ctx, tx, move.account, "world-visit/"+move.id, "world_visit_ready",
			map[string]string{"world_id": move.world, "room_id": grant.Room.ID})
	})
	return grant, err
}

func visitDenied(err error) bool {
	return errors.Is(err, admission.ErrWorldOwnerOffline) || errors.Is(err, admission.ErrForbidden) ||
		errors.Is(err, admission.ErrVisitsClosed) || errors.Is(err, identity.ErrForbidden)
}

func (s *Service) finishDeniedVisit(ctx context.Context, move worldVisitMove, cause error) error {
	if !visitDenied(cause) {
		return cause
	}
	_, err := s.Store.DB().ExecContext(ctx, `DELETE FROM player_world_visit_moves
		WHERE id=$1 AND session_id=$2 AND NOT released AND grant_data IS NULL`, move.id, move.session)
	return errors.Join(cause, err)
}

func (s *Service) redirectReleasedVisit(ctx context.Context, user identity.Identity, move worldVisitMove) (worldVisitMove, error) {
	return postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (worldVisitMove, error) {
		if err := identity.LockGameSession(ctx, tx, user); err != nil {
			return worldVisitMove{}, err
		}
		save, err := readPlayerSave(ctx, tx, user.ID)
		if err != nil {
			return worldVisitMove{}, err
		}
		world, landing, err := s.visitReturnLanding(ctx, tx, user, save)
		if err != nil {
			return worldVisitMove{}, err
		}
		raw, _ := json.Marshal(landing)
		redirected, err := scanWorldVisitMove(tx.QueryRowContext(ctx, `UPDATE player_world_visit_moves
			SET redirected_from=target_world,target_world=$3,target_room='',target=$4::jsonb,own_return=TRUE
			WHERE id=$1 AND session_id=$2 AND released AND grant_data IS NULL
			RETURNING `+worldVisitMoveFields, move.id, user.SessionID, world, raw))
		if err != nil {
			return worldVisitMove{}, err
		}
		return redirected, s.writeVisitReturn(ctx, tx, user.ID, world, landing)
	})
}

func (s *Service) recordVisitDeparture(ctx context.Context, move worldVisitMove) error {
	_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
		var targetOwner string
		if err := tx.QueryRowContext(ctx, `SELECT owner_id FROM world_states WHERE id=$1`, move.world).Scan(&targetOwner); err != nil {
			return struct{}{}, err
		}
		if move.source.Owner == move.account && targetOwner != move.account && !move.returning {
			save, err := readPlayerSave(ctx, tx, move.account)
			if err != nil {
				return struct{}{}, err
			}
			position := save.Position
			if s.enabledHomes[move.source.Mode] {
				position = mapStart(s.layouts[move.source.Mode])
			}
			err = tx.QueryRowContext(ctx, `SELECT x,y,z FROM personal_world_positions WHERE world_id=$1 AND mode_key=$2 AND character_id=$3`,
				move.source.World, move.source.Mode, save.ProtagonistID).Scan(&position.X, &position.Y, &position.Z)
			if err != nil && !postgres.IsMissing(err) {
				return struct{}{}, err
			}
			origin, _ := json.Marshal(visitOrigin{QuestLanding: QuestLanding{Mode: move.source.Mode, Position: position}, World: move.source.World})
			if _, err := tx.ExecContext(ctx, `UPDATE player_saves SET visit_origin=COALESCE(visit_origin,$2::jsonb),away=TRUE WHERE account_id=$1`, move.account, origin); err != nil {
				return struct{}{}, err
			}
		} else if targetOwner == move.account {
			if err := s.writeVisitReturn(ctx, tx, move.account, move.world, move.target); err != nil {
				return struct{}{}, err
			}
		}
		result, err := tx.ExecContext(ctx, `UPDATE player_world_visit_moves SET released=TRUE WHERE id=$1 AND session_id=$2`, move.id, move.session)
		return struct{}{}, postgres.ChangedRevision(result, err)
	})
	return err
}

func (s *Service) writeVisitReturn(ctx context.Context, tx *sql.Tx, account, world string, target QuestLanding) error {
	if s.enabledHomes[target.Mode] {
		landing, _ := json.Marshal(visitOrigin{World: world, QuestLanding: target})
		_, err := tx.ExecContext(ctx, `UPDATE player_saves SET home_landing=$2::jsonb,visit_origin=NULL WHERE account_id=$1`, account, landing)
		return err
	}
	landing, _ := json.Marshal(questLandingReceipt{QuestLanding: target})
	_, err := tx.ExecContext(ctx, `UPDATE player_saves SET world_id=$2,resume_map_key=$3,away=FALSE,
		quest_landing=$4::jsonb,home_landing=NULL,visit_origin=NULL WHERE account_id=$1`, account, world, target.Mode, landing)
	return err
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
		var inProgress bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM player_world_visit_moves WHERE account_id=$1
			AND session_id=$2 AND NOT arrived AND expires_at>clock_timestamp())`, user.ID, user.SessionID).Scan(&inProgress); err != nil {
			return PlayerSave{}, err
		}
		if inProgress {
			return PlayerSave{}, errVisitMoving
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

func (s *Service) visitReturnLanding(ctx context.Context, db worldStateRows, user identity.Identity, save PlayerSave) (string, QuestLanding, error) {
	if origin := s.availableVisitOrigin(save); origin != nil {
		clear, err := s.worldLandingClear(ctx, db, origin.World, origin.Mode, origin.Position)
		if err != nil || clear {
			return origin.World, origin.QuestLanding, err
		}
		if s.enabledHomes[origin.Mode] {
			landing, err := s.defaultVisitLanding(ctx, db, origin.World, user.ID, origin.Mode, user, save)
			return origin.World, landing, err
		}
	}
	landing, err := s.personalSafeLanding(ctx, db, save.WorldID, user.ID, user.ID)
	return save.WorldID, landing, err
}

func (s *Service) RunWorldVisitMoves(ctx context.Context, logger *slog.Logger) {
	jobs.Periodic(ctx, 400*time.Millisecond, 5*time.Second, nil, func(work context.Context) {
		rows, err := s.Store.DB().QueryContext(work, `SELECT id,session_id FROM player_world_visit_moves WHERE grant_data IS NULL AND NOT arrived
			AND next_attempt<=clock_timestamp() AND expires_at>clock_timestamp() ORDER BY next_attempt LIMIT 16`)
		if err != nil {
			return
		}
		var pending []struct{ id, session string }
		for rows.Next() {
			var move struct{ id, session string }
			if rows.Scan(&move.id, &move.session) == nil {
				pending = append(pending, move)
			}
		}
		_ = rows.Close()
		for _, move := range pending {
			if _, err := s.runVisitMove(work, move.id, move.session); err != nil && !errors.Is(err, errVisitMoving) && work.Err() == nil {
				logger.Warn("World visit movement deferred", "visit", move.id, "error", err)
			}
		}
	})
}
