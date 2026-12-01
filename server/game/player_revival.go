package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

var errRosterStillAlive = &httpapi.HTTPError{Status: http.StatusConflict, Code: "roster_still_alive",
	Message: "select another living character before requesting a full revival"}

func otherCharacterAlive(ctx context.Context, tx *sql.Tx, account, except string) (bool, error) {
	var alive bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM player_formations f
		JOIN characters c ON c.id IN (f.first_character_id,f.second_character_id,f.third_character_id)
		LEFT JOIN player_character_vitals v ON v.character_id=c.id
		WHERE f.account_id=$1 AND f.active AND c.account_id=f.account_id AND c.id<>$2 AND COALESCE(v.health,1)>0)`, account, except).Scan(&alive)
	return alive, err
}

func (s *Service) saveRevival(ctx context.Context, tx *sql.Tx, account, character string, save PlayerSave, ownMain bool, position worlds.PersonalPosition) error {
	alive, err := otherCharacterAlive(ctx, tx, account, character)
	if err != nil || alive {
		return err
	}
	if !ownMain {
		position = save.SafePosition
	}
	if layout := s.layouts[save.WorldMode]; layout != nil {
		if point, unlocked := layout.Revival(save.RevivalPoint); unlocked {
			position = worlds.PersonalPosition{X: point.Position.X, Z: point.Position.Z}
		}
	}
	return recordRevival(ctx, tx, account, character, position, "", netcode.ActorState{})
}

func recordRevival(ctx context.Context, tx *sql.Tx, account, character string, position worlds.PersonalPosition, room string, actor netcode.ActorState) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO player_revival_resume (account_id,x,y,z,room_id,actor_id,motion_revision)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, account, position.X, position.Y, position.Z, room, actor.ID, actor.MotionRevision); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE player_saves SET resume_character_id=$2 WHERE account_id=$1`, account, character); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM player_character_vitals v USING player_formations f
		WHERE f.account_id=$1 AND f.active AND v.character_id IN (f.first_character_id,f.second_character_id,f.third_character_id)`, account)
	return err
}

func (s *Service) registerRevival(routes GameplayRoutes) {
	routes.ProtectRoom("PUT /v1/rooms/{room}/revival-points/{point}", s.revivalPoint)
	routes.ProtectRoom("PUT /v1/rooms/{room}/revive", s.revivePlayer)
}

func (s *Service) revivalPoint(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	var input struct {
		Character string `json:"character_id"`
	}
	if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Character, 64) {
		return httpjson.ErrInvalid
	}
	ctx := r.Context()
	err := s.Exploration.WithMember(r.PathValue("room"), user, input.Character, func(seat ExplorationSeat) error {
		member := seat.Observation()
		layout := s.layouts[member.Mode]
		if layout == nil || !member.Personal || !member.HasActor || combat.ReadView(member.Actor).GetHealth() <= 0 {
			return identity.ErrForbidden
		}
		point, found := layout.Revival(r.PathValue("point"))
		if !found || !point.Nearby(exploration.Point{X: member.Actor.X, Z: member.Actor.Z}) {
			return errInteractionOutOfRange
		}
		_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
			if _, err := seat.LockCharacter(ctx, tx); err != nil {
				return struct{}{}, err
			}
			world, err := readMainWorld(ctx, tx, user.ID, member.WorldID)
			if postgres.IsMissing(err) {
				return struct{}{}, identity.ErrForbidden
			}
			if err != nil {
				return struct{}{}, err
			}
			if world.Mode != member.Mode {
				return struct{}{}, identity.ErrForbidden
			}
			_, err = tx.ExecContext(ctx, `WITH unlocked AS (
				INSERT INTO player_revival_unlocks (world_id,point_key) VALUES ($1,$2) ON CONFLICT DO NOTHING RETURNING point_key
			) UPDATE player_main_worlds SET revival_point=unlocked.point_key FROM unlocked WHERE world_id=$1`, world.ID, point.Key)
			return struct{}{}, err
		})
		return err
	})
	return httpjson.NoContent(w, err)
}

func (s *Service) revivePlayer(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	var input struct {
		Character string `json:"character_id"`
	}
	if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Character, 64) {
		return httpjson.ErrInvalid
	}
	ctx, room := r.Context(), r.PathValue("room")
	var defeated netcode.ActorState
	active := input.Character
	inPlace := false
	err := s.Exploration.WithMember(room, user, input.Character, func(seat ExplorationSeat) error {
		member := seat.Observation()
		fighter := combat.ReadView(member.Actor)
		if !member.Personal || !member.HasActor || fighter.GetMaxHealth() == 0 || s.ReleaseDefeatedSeat == nil {
			return identity.ErrForbidden
		}
		defeated = member.Actor
		_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
			if _, err := seat.LockCharacter(ctx, tx); err != nil {
				return struct{}{}, err
			}
			if _, err := tx.ExecContext(ctx, `SELECT 1 FROM player_saves WHERE account_id=$1 FOR UPDATE`, user.ID); err != nil {
				return struct{}{}, err
			}
			save, err := readPlayerSave(ctx, tx, user.ID)
			if err != nil {
				return struct{}{}, err
			}
			if save.RevivalRoom == room && save.revivalActor == uint32(defeated.ID) {
				inPlace = true
				if fighter.GetHealth() > 0 {
					// The prior signal was applied and its response was lost.
					defeated.ID = 0
				}
				return struct{}{}, nil
			}
			if fighter.GetHealth() > 0 || save.Reviving {
				return struct{}{}, identity.ErrForbidden
			}
			var alive bool
			if len(defeated.SeatData) != 0 {
				var formation combat.FormationProgress
				if err := json.Unmarshal(defeated.SeatData, &formation); err != nil {
					return struct{}{}, err
				}
				active, alive = formation.Active, !formation.AllDefeated()
				if !alive {
					if err := selectFormation(ctx, tx, user.ID, formation.ID, active); err != nil {
						return struct{}{}, err
					}
				}
			} else {
				alive, err = otherCharacterAlive(ctx, tx, user.ID, active)
				if err != nil {
					return struct{}{}, err
				}
			}
			if alive {
				return struct{}{}, errRosterStillAlive
			}
			if s.SignalRoom != nil {
				home, err := readMainWorld(ctx, tx, user.ID, member.WorldID)
				if err != nil && !postgres.IsMissing(err) {
					return struct{}{}, err
				}
				if home.ID != "" {
					save.WorldID, save.WorldMode, save.SafePosition, save.RevivalPoint = home.ID, home.Mode, home.SafePosition, home.RevivalPoint
				}
				unlocked := false
				if layout := s.layouts[save.WorldMode]; layout != nil {
					_, unlocked = layout.Revival(save.RevivalPoint)
				}
				if !unlocked {
					inPlace = true
					position := save.SafePosition
					if save.WorldID == member.WorldID && save.WorldMode == member.Mode {
						position = worlds.PersonalPosition{X: defeated.X, Y: defeated.Y, Z: defeated.Z}
					}
					if _, err := tx.ExecContext(ctx, `UPDATE player_saves SET world_id=$2 WHERE account_id=$1 AND world_id<>$2`, user.ID, save.WorldID); err != nil {
						return struct{}{}, err
					}
					return struct{}{}, recordRevival(ctx, tx, user.ID, active, position, room, defeated)
				}
			}
			return struct{}{}, nil
		})
		return err
	})
	if err != nil {
		return err
	}
	if inPlace && defeated.ID != 0 {
		payload, err := json.Marshal(combat.ReviveInPlace{Actor: defeated.ID, Revision: defeated.MotionRevision})
		if err != nil {
			return err
		}
		if _, err := s.SignalRoom(ctx, room, combat.ReviveInPlaceSignal, payload); err != nil {
			return err
		}
	}
	if !inPlace {
		if err := s.ReleaseDefeatedSeat(ctx, room, user, input.Character, defeated.ID, defeated.MotionRevision); err != nil {
			return err
		}
	}
	save, err := s.playerSaveView(ctx, user.ID)
	if err != nil {
		return err
	}
	if inPlace {
		save.RevivalRoom = room
	}
	return httpjson.OK(w, save, nil)
}
