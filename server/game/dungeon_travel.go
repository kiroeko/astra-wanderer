package game

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

const dungeonEntryPassage = ".activity-entry"
const dungeonReturnPassage = ".activity-return"

func (s *Service) enterDungeonParty(w http.ResponseWriter, r *http.Request, caller identity.Identity, routes GameplayRoutes) error {
	var input passagePlayer
	if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Character, 64) {
		return postgres.ErrInvalid
	}
	ctx, room := r.Context(), r.PathValue("room")
	party, activity, entrance, err := s.dungeonPartyEntry(ctx, r.PathValue("party"), room, caller.ID)
	if err != nil {
		return err
	}
	if party.member(caller.ID).Character != input.Character {
		return identity.ErrForbidden
	}
	if !party.Started || party.ActivityRoom == "" {
		return errDungeonPartyNotReady
	}
	request := "dungeon-enter-" + party.ID
	r.Header.Set("Idempotency-Key", request)
	hostRoom, forwarded, err := s.routePassage(w, r, routes, caller, dungeonEntryPassage, input)
	if forwarded || err != nil {
		return err
	}
	if hostRoom == room {
		if err := s.withDungeonEntrance(ctx, room, caller, input.Character, entrance, func(tx *sql.Tx, seat ExplorationSeat) error {
			_, err := lockEntranceParty(ctx, tx, party, seat, caller.ID)
			return err
		}); err != nil {
			return err
		}
	}
	grant, err := s.ActivityRooms.TransferLinkedActivity(ctx, room, party.ActivityRoom, caller, input.Character, dungeonEntryPassage, request,
		func(observed RoomObservation) (admission.LinkedTransfer, error) {
			if !observed.HasActor || !observed.Personal || observed.WorldID != party.World {
				return admission.LinkedTransfer{}, identity.ErrForbidden
			}
			reach, err := s.dungeonEntranceReach(ctx, observed, entrance)
			if err != nil {
				return admission.LinkedTransfer{}, err
			}
			return dungeonActorTransfer(activity.Key, s.layouts[activity.Key].Camp, reach), nil
		})
	return httpjson.OK(w, grant, err)
}

func (s *Service) exitActivity(w http.ResponseWriter, r *http.Request, caller identity.Identity, routes GameplayRoutes) error {
	var input passagePlayer
	if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Character, 64) || !keys.Valid(r.PathValue("room"), 64) {
		return postgres.ErrInvalid
	}
	if s.ActivityRooms == nil {
		return postgres.ErrNotFound
	}
	ctx, room := r.Context(), r.PathValue("room")
	save, err := readPlayerSave(ctx, s.Store.DB(), caller.ID)
	if err != nil {
		return err
	}
	if save.ProtagonistID != input.Character {
		return identity.ErrForbidden
	}
	party, err := readDungeonPartyForRoom(ctx, s.Store.DB(), room, caller.ID)
	if err != nil && !errors.Is(err, postgres.ErrNotFound) {
		return err
	}
	if party.ID != "" {
		if party.member(caller.ID).Character != input.Character {
			return identity.ErrForbidden
		}
		activity, ok := s.activity(party.Activity)
		if ok && activity.Dungeon != nil {
			entrance, found := activity.Dungeon.Entrance(party.Entrance)
			if found {
				grant, fallback, err := s.returnDungeonParty(w, r, caller, routes, party, input, entrance)
				if !fallback {
					if grant == nil {
						return err
					}
					return httpjson.OK(w, *grant, err)
				}
			}
		}
	}
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	forwarded, err := routes.RouteRoom(w, r, room)
	if forwarded || err != nil && !errors.Is(err, postgres.ErrNotFound) {
		return err
	}
	if err := s.ActivityRooms.LeaveActivity(ctx, room, caller, input.Character); err != nil {
		return err
	}
	grant, err := s.OpenOwnedWorld(ctx, caller, save.ProtagonistID, save.WorldMode)
	return httpjson.OK(w, grant, err)
}

func (s *Service) returnDungeonParty(w http.ResponseWriter, r *http.Request, caller identity.Identity, routes GameplayRoutes,
	party DungeonParty, input passagePlayer, entrance DungeonEntrance) (*admission.Grant, bool, error) {
	ctx, room := r.Context(), r.PathValue("room")
	request := "dungeon-return-" + party.ID
	r.Header.Set("Idempotency-Key", request)
	_, forwarded, err := s.routePassage(w, r, routes, caller, dungeonReturnPassage, input)
	if forwarded {
		return nil, false, err
	}
	if err == nil {
		if caller.ID == party.Owner {
			if err := s.ownerLeavesDungeon(ctx, room, caller, input.Character); err != nil {
				return nil, false, err
			}
		}
		var grant admission.Grant
		grant, err = s.transferDungeonReturn(ctx, caller, party, input.Character, entrance)
		if err == nil {
			return &grant, false, nil
		}
	}
	if dungeonReturnFallsBack(err) {
		return nil, true, nil
	}
	return nil, false, err
}

func dungeonReturnFallsBack(err error) bool {
	return errors.Is(err, admission.ErrWorldOwnerOffline) || errors.Is(err, postgres.ErrNotFound) ||
		errors.Is(err, identity.ErrForbidden) || errors.Is(err, netcode.ErrRoomClosed)
}

func (s *Service) transferDungeonReturn(ctx context.Context, caller identity.Identity, party DungeonParty,
	character string, entrance DungeonEntrance) (admission.Grant, error) {
	return s.ActivityRooms.TransferLinkedActivity(ctx, party.ActivityRoom, party.SourceRoom, caller, character,
		dungeonReturnPassage, "dungeon-return-"+party.ID, func(observed RoomObservation) (admission.LinkedTransfer, error) {
			if !observed.HasActor || observed.Personal || observed.Owner != party.Owner || observed.Mode != party.Activity {
				return admission.LinkedTransfer{}, identity.ErrForbidden
			}
			return dungeonActorTransfer(party.SourceMap, entrance.Position, nil), nil
		})
}

func (s *Service) ownerLeavesDungeon(ctx context.Context, room string, user identity.Identity, character string) error {
	if s.Exploration == nil || s.SignalRoom == nil {
		return nil
	}
	err := s.Exploration.WithMember(room, user, character, func(seat ExplorationSeat) error {
		member := seat.Observation()
		if !member.HasActor {
			return nil
		}
		run := dungeonRunFromActor(member.Actor)
		if run == nil || run.Phase != combat.DungeonFighting && run.Phase != combat.DungeonPreparing {
			return nil
		}
		_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
			_, err := seat.LockCharacter(ctx, tx)
			return struct{}{}, err
		})
		if err != nil {
			return err
		}
		_, err = s.SignalRoom(ctx, room, combat.DungeonReturnSignal, []byte("owner_left"))
		if errors.Is(err, netcode.ErrSignalRejected) {
			return nil
		}
		return err
	})
	// A repeated exit can find the seat already transferred. Its existing
	// passage receipt still uses the same account and session checks.
	if errors.Is(err, identity.ErrForbidden) || errors.Is(err, postgres.ErrNotFound) || errors.Is(err, netcode.ErrRoomClosed) {
		return nil
	}
	return err
}

func dungeonActorTransfer(mode string, spawn combat.SpawnPosition, allowed func(netcode.ActorState) bool) admission.LinkedTransfer {
	return admission.LinkedTransfer{Mode: mode, PrepareAdmission: func(actor netcode.ActorState, source, destination []byte) ([]byte, error) {
		if allowed != nil && !allowed(actor) {
			return nil, errInteractionOutOfRange
		}
		var transfer combat.FormationPassage
		if err := json.Unmarshal(source, &transfer); err != nil {
			return nil, err
		}
		if transfer.Formation == nil || transfer.Formation.Validate() != nil {
			return nil, postgres.ErrConflict
		}
		fighter := combat.ReadView(actor)
		if transfer.Health != fighter.GetHealth() || transfer.Formation.Active != fighter.GetCharacterId() {
			return nil, postgres.ErrConflict
		}
		var profile combat.PlayerProfile
		if err := json.Unmarshal(destination, &profile); err != nil {
			return nil, err
		}
		roster := profile.Formation
		if roster == nil {
			return nil, postgres.ErrConflict
		}
		for i := range roster.Members {
			arriving := &roster.Members[i]
			for _, leaving := range transfer.Formation.Members {
				if leaving.ID == arriving.ID && leaving.Profile.Health != nil {
					arriving.Profile.Health = leaving.Profile.Health
					break
				}
			}
			arriving.Profile.Passage = nil
		}
		chooseLivingFighter(roster)
		profile.Spawn, profile.SpawnY, profile.Passage = &spawn, 0, nil
		return json.Marshal(profile)
	}}
}
