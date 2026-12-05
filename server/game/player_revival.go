package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/scene"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

var errRosterStillAlive = &httpapi.HTTPError{Status: http.StatusConflict, Code: "roster_still_alive",
	Message: "the formation still has a living character"}

func (s *Service) registerRevival(routes GameplayRoutes) {
	routes.Protect("GET /v1/player-save/revival", s.currentRevival)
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
	err := s.PersonalWorld.UpdatePersonalMemberWorld(ctx, r.PathValue("room"), user, input.Character, func(tx *sql.Tx,
		saved worlds.Snapshot, member RoomObservation, _ worlds.MemberAccess) (json.RawMessage, error) {
		layout := s.layouts[member.Mode]
		if layout == nil || layout.Home || member.Owner != user.ID || !member.HasActor || combat.ReadView(member.Actor).GetHealth() <= 0 {
			return nil, identity.ErrForbidden
		}
		point, found := layout.Revival(r.PathValue("point"))
		if !found || point.Hidden {
			return nil, exploration.ErrInteractionOutOfRange
		}
		reachable, err := pointReachability(ctx, tx, layout, member)
		if err != nil {
			return nil, err
		}
		if !reachable(member.Actor, point.SpatialPoint(), point.Radius) {
			return nil, exploration.ErrInteractionOutOfRange
		}
		world, err := scene.ReadMainWorld(ctx, tx, user.ID, member.WorldID)
		if postgres.IsMissing(err) {
			return nil, identity.ErrForbidden
		}
		if err != nil {
			return nil, err
		}
		if !s.landings().InMainWorld(world.Mode, member.Mode) {
			return nil, identity.ErrForbidden
		}
		now := time.Now()
		if err := scene.RecordBeaconUseTx(ctx, tx, world.ID, user.ID, scene.BeaconVisit{Map: layout.Key, Point: point.Key, VisitedAt: now}); err != nil {
			return nil, err
		}
		if point.Automatic {
			return nil, nil
		}
		return exploration.UnlockRevivalPoint(saved.Data, layout.Key, point.Key, now)
	})
	return httpjson.NoContent(w, err)
}

type revivalDestination struct {
	mapKey   string
	point    exploration.RevivalPoint
	accident string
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
		return s.writeRevivalGrant(w, ctx, room, user, input.Character, request, revivalDestination{})
	}
	target, err := s.reviveOnAuthority(ctx, room, user, input.Character, nil)
	if err != nil {
		return err
	}
	if target.mapKey != "" {
		return s.writeRevivalGrant(w, ctx, room, user, input.Character, request, target)
	}
	return httpjson.OK(w, revivePlayerResult{}, nil)
}

// reviveOnAuthority performs same-map recovery or returns an authorized
// destination for the normal linked-map transfer path.
func (s *Service) reviveOnAuthority(ctx context.Context, room string, user identity.Identity, character string,
	expected *netcode.ActorState) (revivalDestination, error) {
	var target revivalDestination
	err := s.Exploration.WithMember(room, user, character, func(seat ExplorationSeat) error {
		member := seat.Observation()
		if layout := s.layouts[member.Mode]; !member.HasActor || layout == nil || layout.Home || layout.Dungeon != nil && !layout.Dungeon.Quest {
			return identity.ErrForbidden
		}
		if expected != nil && (member.Actor.ID != expected.ID || member.Actor.MotionRevision != expected.MotionRevision) {
			return errRosterStillAlive
		}
		var accident string
		if expected != nil {
			accident = combat.ReadView(*expected).GetRecoveryAccident()
		}
		if err := requireRecovery(member.Actor, accident); err != nil {
			return err
		}
		_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
			if _, err := seat.LockCharacter(ctx, tx); err != nil {
				return struct{}{}, err
			}
			selected, err := s.recoveryDestination(ctx, tx, user.ID, member, accident)
			if err != nil {
				return struct{}{}, err
			}
			if selected.mapKey != "" && selected.mapKey != member.Mode {
				target = selected
				return struct{}{}, nil
			}

			signal := combat.ReviveInPlace{Actor: member.Actor.ID, Revision: member.Actor.MotionRevision, Beacon: selected.point.Key, Accident: accident}
			if accident != "" {
				landing := netcode.SpatialPosition(selected.point.SpatialPoint())
				signal.Landing = &landing
			}
			payload, err := json.Marshal(signal)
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
	return target, err
}

func requireRecovery(actor netcode.ActorState, accident string) error {
	if combat.ReadView(actor).GetRecoveryAccident() != accident {
		return errRosterStillAlive
	}
	if accident != "" {
		return nil
	}
	return requireDefeatedFormation(actor)
}

func (s *Service) recoveryDestination(ctx context.Context, tx *sql.Tx, account string, member RoomObservation, accident string) (revivalDestination, error) {
	if accident == "" {
		return s.revivalDestination(ctx, tx, account, member)
	}
	if !member.Personal {
		return revivalDestination{}, identity.ErrForbidden
	}
	landing, err := s.landings().PersonalSafeLanding(ctx, tx, member.WorldID, member.Owner, account)
	if err != nil {
		return revivalDestination{}, err
	}
	point := exploration.RevivalPoint{Position: exploration.Point{X: landing.Position.X, Z: landing.Position.Z}, Height: landing.Position.Y}
	return revivalDestination{mapKey: landing.Mode, point: point, accident: accident}, nil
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
	cursors, err := quests.ReadCursors(ctx, tx, account)
	if err != nil {
		return revivalDestination{}, err
	}
	if quest, playing := s.quests.Entered(cursors); playing && quests.UsesLocalRevival(quest, member.Mode) {
		point, found := s.taskRevivalPoint(quest, member.Mode)
		if !found {
			return revivalDestination{}, postgres.ErrNotFound
		}
		return revivalDestination{mapKey: member.Mode, point: point}, nil
	}
	world, err := scene.ReadMainWorld(ctx, tx, member.Owner, member.WorldID)
	if err != nil {
		return revivalDestination{}, err
	}
	if !member.Personal || !s.landings().InMainWorld(world.Mode, member.Mode) {
		return revivalDestination{}, identity.ErrForbidden
	}
	return s.worldRevivalDestination(ctx, tx, account, member.Owner, world)
}

func (s *Service) taskRevivalPoint(quest quests.Definition, mode string) (exploration.RevivalPoint, bool) {
	layout := s.layouts[mode]
	if layout == nil {
		return exploration.RevivalPoint{}, false
	}
	if quest.Required {
		return layout.StartingBeacon()
	}
	return quests.RevivalBeacon(quest, layout)
}

func (s *Service) worldRevivalDestination(ctx context.Context, db scene.Reader, account, owner string, world scene.MainWorld) (revivalDestination, error) {
	landing, err := s.landings().WorldBeacon(ctx, db, account, owner, world)
	return revivalDestination{mapKey: landing.Mode, point: landing.Point}, err
}

func (s *Service) writeRevivalGrant(w http.ResponseWriter, ctx context.Context, room string, user identity.Identity,
	character, request string, target revivalDestination) error {
	grant, err := s.reviveBetweenMaps(ctx, room, user, character, request, target)
	return httpjson.OK(w, revivePlayerResult{Grant: &grant}, err)
}

func (s *Service) reviveBetweenMaps(ctx context.Context, room string, user identity.Identity,
	character, request string, target revivalDestination) (admission.Grant, error) {
	return s.Passages.Transfer(ctx, room, user, character, exploration.RevivalPassageKey, request,
		func(member RoomObservation) (admission.LinkedTransfer, error) {
			if target.mapKey == "" || !member.Personal || !member.HasActor {
				return admission.LinkedTransfer{}, identity.ErrForbidden
			}
			if err := requireRecovery(member.Actor, target.accident); err != nil {
				return admission.LinkedTransfer{}, err
			}
			return admission.LinkedTransfer{Mode: target.mapKey, PrepareAdmission: func(actor netcode.ActorState, transfer, data []byte) ([]byte, error) {
				if err := requireRecovery(actor, target.accident); err != nil {
					return nil, err
				}
				var state combat.FormationPassage
				if err := json.Unmarshal(transfer, &state); err != nil {
					return nil, err
				}
				if target.accident == "" && state.Health != 0 || state.Formation == nil || state.Formation.Validate() != nil ||
					state.Formation.Active != combat.ReadView(actor).GetCharacterId() {
					return nil, postgres.ErrConflict
				}
				var profile combat.PlayerProfile
				if err := json.Unmarshal(data, &profile); err != nil {
					return nil, err
				}
				if target.accident == "" {
					for _, member := range state.Formation.Members {
						if member.Profile.Health == nil || *member.Profile.Health != 0 {
							return nil, errRosterStillAlive
						}
					}
					combat.RestoreFormationHealth(&profile, state.Formation)
				} else {
					for i := range state.Formation.Members {
						member := &state.Formation.Members[i]
						if member.ID == state.Formation.Active {
							health := combat.AccidentRecoveryHealth(*member.Profile.Attributes.Effective().MaxHealth)
							member.Profile.Health, member.Profile.Passage = &health, nil
							profile.Health, profile.Passage = &health, nil
							break
						}
					}
				}
				profile.Formation, profile.Spawn, profile.SpawnY = state.Formation, &target.point.Position, target.point.Height
				return json.Marshal(profile)
			}}, nil
		})
}

func (s *Service) resumeDefeatedWorld(ctx context.Context, account string, save PlayerSave, mode string) (string, error) {
	if save.questLanding != nil || save.RequiredQuest != nil || save.MainQuest != nil || mode != save.WorldMode && !s.landings().InMainWorld(save.WorldMode, mode) {
		return mode, nil
	}
	return postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (string, error) {
		dead, err := combat.SavedFormationWiped(ctx, tx, account)
		if err != nil || !dead {
			return mode, err
		}
		target, err := s.revivalDestination(ctx, tx, account, RoomObservation{
			Mode: mode, Owner: account, WorldID: save.WorldID, Personal: true,
		})
		return target.mapKey, err
	})
}

func (s *Service) restoreDefeatedAdmission(ctx context.Context, tx *sql.Tx, room directory.RoomView, account string,
	save PlayerSave, profile *combat.PlayerProfile, formation *combat.FormationAdmission) error {
	if save.dungeonRoom != "" && room.Personal {
		// This arrival is the first homeward passage after the challenge.
		// Keep its saved vitals and let the destination run its revival clock.
		return nil
	}
	if layout := s.layouts[room.Mode]; layout == nil || layout.Home ||
		layout.Dungeon != nil && !layout.Dungeon.Quest {
		return nil
	}
	for _, member := range formation.Members {
		if member.Profile.Health == nil || *member.Profile.Health != 0 {
			return nil
		}
	}
	if !room.Personal && !slices.ContainsFunc(s.quests, func(quest quests.Definition) bool { return quest.RoomVariant == room.Mode }) {
		return nil
	}
	if save.questLanding == nil || room.Owner != account || save.WorldID != room.WorldID || save.questLanding.Mode != room.Mode {
		target, err := s.revivalDestination(ctx, tx, account, RoomObservation{Mode: room.Mode,
			Owner: room.Owner, WorldID: room.WorldID, Personal: room.Personal})
		if err != nil {
			return err
		}
		if target.mapKey != room.Mode {
			// A linked transfer replaces this preliminary destination
			// profile with its own already authorized landing.
			return nil
		}
		profile.Spawn, profile.SpawnY = &target.point.Position, target.point.Height
	}
	combat.RestoreFormationHealth(profile, formation)
	return nil
}
