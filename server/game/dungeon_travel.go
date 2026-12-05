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
	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/scene"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

const dungeonEntryPassage = ".activity-entry"
const dungeonGatherPassage = ".activity-gather"
const dungeonReturnPassage = ".activity-return"

func (s *Service) enterDungeonParty(w http.ResponseWriter, r *http.Request, caller identity.Identity, routes GameplayRoutes) error {
	var input passagePlayer
	if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Character, 64) {
		return postgres.ErrInvalid
	}
	ctx, room := r.Context(), r.PathValue("room")
	party, activity, entrance, err := s.dungeonPartyEntry(ctx, r.PathValue("party"), "", caller.ID)
	if err != nil {
		return err
	}
	if party.Member(caller.ID).Character != input.Character {
		return identity.ErrForbidden
	}
	if !party.Started || party.ActivityRoom == "" {
		return errDungeonPartyNotReady
	}
	if room != party.SourceRoom {
		return s.gatherDungeonPartyMember(w, r, caller, routes, party, entrance, input)
	}
	request := "dungeon-enter-" + party.ID
	r.Header.Set("Idempotency-Key", request)
	hostRoom, forwarded, err := s.routePassage(w, r, routes, caller, dungeonEntryPassage, input)
	if forwarded || err != nil {
		return err
	}
	if hostRoom == room {
		if err := s.placeAtDungeonEntrance(ctx, room, caller, input.Character, party, entrance); err != nil {
			return err
		}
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
			return dungeonActorTransfer(activity.Key, s.layouts[activity.Key].DungeonSpawn(), reach), nil
		})
	return httpjson.OK(w, grant, err)
}

func (s *Service) gatherDungeonPartyMember(w http.ResponseWriter, r *http.Request, caller identity.Identity,
	routes GameplayRoutes, party dungeons.Party, entrance dungeons.Entrance, input passagePlayer) error {
	ctx, room := r.Context(), r.PathValue("room")
	if grant, handled, err := s.gatherDungeonFromHome(ctx, caller, party, entrance, input.Character, room); handled || err != nil {
		return httpjson.OK(w, grant, err)
	}
	request := "dungeon-gather-" + party.ID
	r.Header.Set("Idempotency-Key", request)
	hostRoom, forwarded, err := s.routePassage(w, r, routes, caller, dungeonGatherPassage, input)
	if forwarded || err != nil {
		return err
	}
	if hostRoom == room {
		if err := s.withDungeonMember(ctx, room, caller, input.Character, nil, func(tx *sql.Tx, seat ExplorationSeat) error {
			if _, err := lockActiveDungeonParty(ctx, tx, party.ID, caller.ID); err != nil {
				return err
			}
			return s.authorizeDungeonPartyMap(ctx, tx, party, seat.Observation())
		}); err != nil {
			return err
		}
	}
	grant, err := s.Passages.Transfer(ctx, room, caller, input.Character, dungeonGatherPassage, request,
		func(member RoomObservation) (admission.LinkedTransfer, error) {
			if err := s.authorizeDungeonPartyMap(ctx, s.Store.DB(), party, member); err != nil {
				return admission.LinkedTransfer{}, err
			}
			clear, err := s.landings().LandingClear(ctx, s.Store.DB(), party.World, entrance.Map, worlds.PersonalPosition(entrance.Position))
			if err != nil {
				return admission.LinkedTransfer{}, err
			}
			if !clear {
				return admission.LinkedTransfer{}, exploration.ErrInteractionOutOfRange
			}
			return dungeonActorTransfer(entrance.Map, entrance.Position, func(actor netcode.ActorState) bool {
				return combat.ReadView(actor).GetHealth() > 0
			}), nil
		})
	return httpjson.OK(w, grant, err)
}

func (s *Service) gatherDungeonFromHome(ctx context.Context, caller identity.Identity, party dungeons.Party, entrance dungeons.Entrance,
	character, room string,
) (admission.Grant, bool, error) {
	if len(s.enabledHomes) == 0 {
		return admission.Grant{}, false, nil
	}
	move, err := scene.VisitFromRoom(ctx, s.Store.DB(), caller, room, party.World)
	if err == nil && s.enabledHomes[move.Source.Mode] {
		grant, err := s.runVisitMove(ctx, move.ID, caller.SessionID)
		return grant, true, err
	}
	if err != nil && !postgres.IsMissing(err) {
		return admission.Grant{}, false, err
	}
	held, err := s.ActivityRooms.CharacterRoom(ctx, character)
	if err != nil {
		if dungeonRoomMissing(err) {
			return admission.Grant{}, false, nil
		}
		return admission.Grant{}, false, err
	}
	if held.ID != room || !s.enabledHomes[held.Mode] {
		return admission.Grant{}, false, nil
	}
	move, err = postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (scene.VisitMove, error) {
		if err := identity.LockGameSession(ctx, tx, caller); err != nil {
			return scene.VisitMove{}, err
		}
		current, err := lockActiveDungeonParty(ctx, tx, party.ID, caller.ID)
		if err != nil {
			return scene.VisitMove{}, err
		}
		if !current.Started || current.Member(caller.ID).Character != character {
			return scene.VisitMove{}, identity.ErrForbidden
		}
		position := worlds.PersonalPosition(entrance.Position)
		clear, err := s.landings().LandingClear(ctx, tx, party.World, entrance.Map, position)
		if err != nil {
			return scene.VisitMove{}, err
		}
		if !clear {
			return scene.VisitMove{}, exploration.ErrInteractionOutOfRange
		}
		if caller.ID != party.Owner {
			if err := admission.AuthorizeConfirmedVisitTx(ctx, tx, party.World, party.Owner, caller.ID, caller.SessionID); err != nil {
				return scene.VisitMove{}, err
			}
		}
		move, err := s.stageWorldVisitTx(ctx, tx, caller, party.World, false)
		if err != nil {
			return scene.VisitMove{}, err
		}
		if move.Source.Room != held.ID || !s.enabledHomes[move.Source.Mode] || move.Character != character {
			return scene.VisitMove{}, identity.ErrForbidden
		}
		if !move.Released {
			move.Target = scene.Landing{Mode: entrance.Map, Position: position}
			if err := scene.SetVisitTargetTx(ctx, tx, move); err != nil {
				return scene.VisitMove{}, err
			}
		}
		return move, nil
	})
	if err != nil {
		return admission.Grant{}, true, err
	}
	grant, err := s.runVisitMove(ctx, move.ID, caller.SessionID)
	return grant, true, err
}

func (s *Service) placeAtDungeonEntrance(ctx context.Context, room string, caller identity.Identity, character string,
	party dungeons.Party, entrance dungeons.Entrance) error {
	var relocation *combat.PlayerRelocation
	err := s.withDungeonMember(ctx, room, caller, character, nil, func(tx *sql.Tx, seat ExplorationSeat) error {
		if _, err := lockEntranceParty(ctx, tx, party, seat, caller.ID); err != nil {
			return err
		}
		member := seat.Observation()
		reach, err := s.dungeonEntranceReach(ctx, member, entrance)
		if err != nil || reach(member.Actor) {
			return err
		}
		clear, err := s.landings().LandingClear(ctx, tx, party.World, entrance.Map, worlds.PersonalPosition(entrance.Position))
		if err != nil {
			return err
		}
		if !clear || combat.ReadView(member.Actor).GetHealth() <= 0 {
			return exploration.ErrInteractionOutOfRange
		}
		relocation = &combat.PlayerRelocation{Actor: member.Actor.ID, Revision: member.Actor.MotionRevision,
			Position: netcode.SpatialPosition(entrance.Position)}
		return nil
	})
	if err != nil || relocation == nil {
		return err
	}
	raw, err := json.Marshal(relocation)
	if err != nil {
		return err
	}
	_, err = s.SignalRoom(ctx, room, combat.RelocatePlayerSignal, raw)
	if errors.Is(err, netcode.ErrSignalRejected) {
		return exploration.ErrInteractionOutOfRange
	}
	return err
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
	if receipt, err := scene.ReadDungeonReturn(ctx, s.Store.DB(), room, caller, input.Character); err == nil {
		grant, err := s.resumeDungeonReturnRequest(ctx, receipt)
		return httpjson.OK(w, grant, err)
	} else if !postgres.IsMissing(err) {
		return err
	}
	party, err := dungeons.ReadPartyForRoom(ctx, s.Store.DB(), room, caller.ID)
	if err != nil && !errors.Is(err, postgres.ErrNotFound) {
		return err
	}
	if party.ID != "" {
		if party.Member(caller.ID).Character != input.Character {
			return identity.ErrForbidden
		}
		r.Header.Set("Idempotency-Key", "dungeon-return-"+party.ID)
		_, forwarded, err := s.routePassage(w, r, routes, caller, dungeonReturnPassage, input)
		if forwarded {
			return err
		}
		if err == nil {
			grant, err := s.departDungeon(ctx, room, caller, input.Character, party)
			return httpjson.OK(w, grant, err)
		}
		if !dungeonReturnFallsBack(err) {
			return err
		}
	}
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	forwarded, err := routes.RouteRoom(w, r, room)
	if forwarded {
		return err
	}
	if errors.Is(err, postgres.ErrNotFound) || errors.Is(err, directory.ErrNotFound) {
		// Retirement may have removed the route just after writing the
		// return. Check the receipt once more before reporting a lost room.
		if receipt, lookup := scene.ReadDungeonReturn(ctx, s.Store.DB(), room, caller, input.Character); lookup == nil {
			grant, err := s.resumeDungeonReturnRequest(ctx, receipt)
			return httpjson.OK(w, grant, err)
		}
	}
	if err != nil {
		return err
	}
	grant, err := s.departDungeon(ctx, room, caller, input.Character, party)
	return httpjson.OK(w, grant, err)
}

// LeaveDungeonSeat applies the same voluntary exit rules to generic room
// clients, which do not require a destination grant in the response.
func (s *Service) LeaveDungeonSeat(ctx context.Context, room string, caller identity.Identity, character string) error {
	party, err := dungeons.ReadPartyForRoom(ctx, s.Store.DB(), room, caller.ID)
	if err != nil && !errors.Is(err, postgres.ErrNotFound) {
		return err
	}
	_, err = s.departDungeon(ctx, room, caller, character, party)
	return err
}

func (s *Service) departDungeon(ctx context.Context, room string, caller identity.Identity, character string,
	party dungeons.Party) (admission.Grant, error) {
	receipt, err := scene.ReadDungeonReturn(ctx, s.Store.DB(), room, caller, character)
	if err == nil {
		return s.resumeDungeonReturnRequest(ctx, receipt)
	}
	if !postgres.IsMissing(err) {
		return admission.Grant{}, err
	}
	save, err := readPlayerSave(ctx, s.Store.DB(), caller.ID)
	if err != nil {
		return admission.Grant{}, err
	}
	if save.ProtagonistID != character || party.ID != "" && party.Member(caller.ID).Character != character {
		return admission.Grant{}, identity.ErrForbidden
	}
	if party.ID != "" {
		if caller.ID == party.Owner {
			if err := s.ownerLeavesDungeon(ctx, room, caller, character); err != nil {
				return admission.Grant{}, err
			}
		}
		if activity, found := s.activity(party.Activity); found && activity.Dungeon != nil {
			if _, found := activity.Dungeon.Entrance(party.Entrance); found {
				grant, err := s.transferDungeonReturn(ctx, caller, party, character)
				if !dungeonReturnFallsBack(err) {
					return grant, err
				}
			}
		}
	}
	receipt, err = s.stageDungeonReturn(ctx, room, caller, character, save)
	if err != nil {
		// Another request may have committed the receipt and released the
		// source between the initial lookup and member validation.
		latest, lookup := scene.ReadDungeonReturn(ctx, s.Store.DB(), room, caller, character)
		if lookup != nil {
			return admission.Grant{}, err
		}
		receipt = latest
	}
	return s.resumeDungeonReturnRequest(ctx, receipt)
}

func (s *Service) resumeDungeonReturnRequest(ctx context.Context, receipt scene.DungeonReturn) (admission.Grant, error) {
	grant, err := s.resumeDungeonReturn(ctx, receipt)
	if err != nil && !errors.Is(err, directory.ErrUnauthorized) && !errors.Is(err, identity.ErrForbidden) &&
		!errors.Is(err, identity.ErrUnauthorized) {
		return admission.Grant{}, errDungeonReturnPending
	}
	return grant, err
}

func dungeonReturnFallsBack(err error) bool {
	return errors.Is(err, admission.ErrWorldOwnerOffline) || errors.Is(err, postgres.ErrNotFound) ||
		errors.Is(err, admission.ErrVisitsClosed) || errors.Is(err, directory.ErrNotFound) ||
		errors.Is(err, identity.ErrForbidden) || errors.Is(err, netcode.ErrRoomClosed) || postgres.IsMissing(err)
}

func (s *Service) transferDungeonReturn(ctx context.Context, caller identity.Identity, party dungeons.Party,
	character string) (admission.Grant, error) {
	landing, err := dungeons.PartyReturnLanding(ctx, s.Store.DB(), s.landings(), party, caller.ID, character)
	if err != nil {
		if postgres.IsMissing(err) {
			err = postgres.ErrNotFound
		}
		return admission.Grant{}, err
	}
	room, err := s.ActivityRooms.PersonalMapRoom(ctx, party.SourceRoom, landing.Mode)
	if err != nil {
		return admission.Grant{}, err
	}
	return s.ActivityRooms.TransferLinkedActivity(ctx, party.ActivityRoom, room.ID, caller, character,
		dungeonReturnPassage, "dungeon-return-"+party.ID, func(observed RoomObservation) (admission.LinkedTransfer, error) {
			if !observed.HasActor || observed.Personal || observed.Owner != party.Owner || observed.Mode != party.Activity {
				return admission.LinkedTransfer{}, identity.ErrForbidden
			}
			return dungeonActorTransfer(landing.Mode, spatial.Point(landing.Position), nil), nil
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

func dungeonActorTransfer(mode string, spawn spatial.Point, allowed func(netcode.ActorState) bool) admission.LinkedTransfer {
	return admission.LinkedTransfer{Mode: mode, PrepareAdmission: func(actor netcode.ActorState, source, destination []byte) ([]byte, error) {
		if allowed != nil && !allowed(actor) {
			return nil, exploration.ErrInteractionOutOfRange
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
		profile.Spawn, profile.SpawnY, profile.Passage = &combat.SpawnPosition{X: spawn.X, Z: spawn.Z}, spawn.Y, nil
		return json.Marshal(profile)
	}}
}
