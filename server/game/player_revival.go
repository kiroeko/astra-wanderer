package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

var errRosterStillAlive = &httpapi.HTTPError{Status: http.StatusConflict, Code: "roster_still_alive",
	Message: "the formation still has a living character"}

func (s *Service) registerRevival(routes GameplayRoutes) {
	routes.ProtectRoom("PUT /v1/rooms/{room}/revival-points/{point}", s.revivalPoint)
	routes.Protect("PUT /v1/rooms/{room}/revive", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		return s.revivePlayer(w, r, user, routes)
	})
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
		if layout == nil || !member.Personal || member.Owner != user.ID || !member.HasActor || combat.ReadView(member.Actor).GetHealth() <= 0 {
			return identity.ErrForbidden
		}
		point, found := layout.Revival(r.PathValue("point"))
		if !found || !layout.CanTouchBeacon(point, member.Actor) {
			return errInteractionOutOfRange
		}
		_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
			if _, err := seat.LockCharacter(ctx, tx); err != nil {
				return struct{}{}, err
			}
			reachable, err := interactionReachability(ctx, tx, layout, member)
			if err != nil {
				return struct{}{}, err
			}
			if !reachable(member.Actor, point.SpatialPoint()) {
				return struct{}{}, errInteractionOutOfRange
			}
			world, err := readMainWorld(ctx, tx, user.ID, member.WorldID)
			if postgres.IsMissing(err) {
				return struct{}{}, identity.ErrForbidden
			}
			if err != nil {
				return struct{}{}, err
			}
			if world.Mode != member.Mode && layout.Parent != world.Mode {
				return struct{}{}, identity.ErrForbidden
			}
			return struct{}{}, touchWorldBeacon(ctx, tx, world.ID, layout.Key, point.Key, time.Now(), true)
		})
		return err
	})
	return httpjson.NoContent(w, err)
}

type revivalDestination struct {
	mapKey string
	point  exploration.RevivalPoint
}

type revivePlayerResult struct {
	Grant *admission.Grant `json:"grant,omitempty"`
}

func (s *Service) revivePlayer(w http.ResponseWriter, r *http.Request, user identity.Identity, routes GameplayRoutes) error {
	var input passagePlayer
	if err := httpjson.Read(w, r, &input); err != nil {
		return err
	}
	ctx, room, request := r.Context(), r.PathValue("room"), r.Header.Get("Idempotency-Key")
	hostRoom, forwarded, err := s.routePassage(w, r, routes, user, exploration.RevivalPassageKey, input)
	if forwarded || err != nil {
		return err
	}
	if hostRoom != room {
		// The durable passage already owns this request. Its original
		// source actor may have departed before the response reached us.
		return s.reviveBetweenMaps(w, ctx, room, user, input.Character, request, revivalDestination{})
	}

	var target revivalDestination
	err = s.Exploration.WithMember(room, user, input.Character, func(seat ExplorationSeat) error {
		member := seat.Observation()
		if !member.Personal || !member.HasActor || s.layouts[member.Mode] == nil {
			return identity.ErrForbidden
		}
		if err := requireDefeatedFormation(member.Actor); err != nil {
			return err
		}
		_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
			if _, err := seat.LockCharacter(ctx, tx); err != nil {
				return struct{}{}, err
			}
			selected, err := s.revivalDestination(ctx, tx, user.ID, member)
			if err != nil {
				return struct{}{}, err
			}
			if selected.mapKey != "" && selected.mapKey != member.Mode {
				target = selected
				return struct{}{}, nil
			}

			payload, err := json.Marshal(combat.ReviveInPlace{Actor: member.Actor.ID,
				Revision: member.Actor.MotionRevision, Beacon: selected.point.Key})
			if err != nil {
				return struct{}{}, err
			}
			_, err = s.SignalRoom(ctx, room, combat.ReviveInPlaceSignal, payload)
			if errors.Is(err, netcode.ErrSignalRejected) {
				err = errRosterStillAlive
			}
			return struct{}{}, err
		})
		return err
	})
	if err != nil {
		return err
	}
	if target.mapKey != "" {
		return s.reviveBetweenMaps(w, ctx, room, user, input.Character, request, target)
	}
	return httpjson.OK(w, revivePlayerResult{}, nil)
}

func requireDefeatedFormation(actor netcode.ActorState) error {
	fighter := combat.ReadView(actor)
	if fighter.GetMaxHealth() == 0 || len(actor.SeatData) == 0 {
		return identity.ErrForbidden
	}
	if fighter.GetHealth() > 0 {
		return errRosterStillAlive
	}
	var formation combat.FormationProgress
	if err := json.Unmarshal(actor.SeatData, &formation); err != nil {
		return err
	}
	if !formation.AllDefeated() {
		return errRosterStillAlive
	}
	return nil
}

func (s *Service) revivalDestination(ctx context.Context, tx *sql.Tx, account string, member RoomObservation) (revivalDestination, error) {
	cursors, err := readQuestCursors(ctx, tx, account)
	if err != nil {
		return revivalDestination{}, err
	}
	if quest, playing := s.quests.entered(cursors); playing && (quest.Required || quest.LockTravel || quest.Area != nil) {
		return revivalDestination{}, nil
	}
	world, err := readMainWorld(ctx, tx, member.Owner, member.WorldID)
	if postgres.IsMissing(err) && account == member.Owner {
		return revivalDestination{}, nil
	}
	if err != nil {
		return revivalDestination{}, err
	}
	source := s.layouts[member.Mode]
	if member.Mode != world.Mode && source.Parent != world.Mode {
		return revivalDestination{}, identity.ErrForbidden
	}
	rows, err := tx.QueryContext(ctx, `SELECT map_key,point_key FROM player_revival_unlocks
		WHERE world_id=$1 ORDER BY visited_at DESC,map_key,point_key`, world.ID)
	if err != nil {
		return revivalDestination{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var mapKey, pointKey string
		if err := rows.Scan(&mapKey, &pointKey); err != nil {
			return revivalDestination{}, err
		}
		layout := s.layouts[mapKey]
		if layout == nil || mapKey != world.Mode && layout.Parent != world.Mode {
			continue
		}
		// A beacon grants no admission to an independently managed map.
		if member.Owner != account && mapKey != member.Mode && (source.Home || layout.Home) {
			continue
		}
		if point, found := layout.Revival(pointKey); found {
			return revivalDestination{mapKey: mapKey, point: point}, nil
		}
	}
	return revivalDestination{}, rows.Err()
}

func (s *Service) reviveBetweenMaps(w http.ResponseWriter, ctx context.Context, room string, user identity.Identity,
	character, request string, target revivalDestination) error {
	grant, err := s.Passages.Transfer(ctx, room, user, character, exploration.RevivalPassageKey, request,
		func(member RoomObservation) (admission.LinkedTransfer, error) {
			if target.mapKey == "" || !member.Personal || !member.HasActor {
				return admission.LinkedTransfer{}, identity.ErrForbidden
			}
			if err := requireDefeatedFormation(member.Actor); err != nil {
				return admission.LinkedTransfer{}, err
			}
			return admission.LinkedTransfer{Mode: target.mapKey, PrepareAdmission: func(actor netcode.ActorState, transfer, data []byte) ([]byte, error) {
				if err := requireDefeatedFormation(actor); err != nil {
					return nil, err
				}
				var state combat.FormationPassage
				if err := json.Unmarshal(transfer, &state); err != nil {
					return nil, err
				}
				if state.Health != 0 || state.Formation == nil || state.Formation.Validate() != nil ||
					state.Formation.Active != combat.ReadView(actor).GetCharacterId() {
					return nil, postgres.ErrConflict
				}
				var profile combat.PlayerProfile
				if err := json.Unmarshal(data, &profile); err != nil {
					return nil, err
				}
				for i := range state.Formation.Members {
					body := &state.Formation.Members[i].Profile
					if body.Health == nil || *body.Health != 0 {
						return nil, errRosterStillAlive
					}
					body.Health, body.Passage = nil, nil
				}
				profile.Health, profile.Passage = nil, nil
				profile.Formation, profile.Spawn, profile.SpawnY = state.Formation, &target.point.Position, target.point.Height
				return json.Marshal(profile)
			}}, nil
		})
	if err != nil {
		return err
	}
	return httpjson.OK(w, revivePlayerResult{Grant: &grant}, nil)
}
