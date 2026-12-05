package game

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

var errDungeonPartyNotReady = &httpapi.HTTPError{Status: http.StatusConflict, Code: "dungeon_party_not_ready",
	Message: "everyone in the party must accept and confirm readiness"}
var errDungeonInvitePending = &httpapi.HTTPError{Status: http.StatusConflict, Code: "dungeon_invite_pending",
	Message: "accept the dungeon invitation before setting readiness"}

func (s *Service) registerDungeonParties(routes GameplayRoutes) {
	routes.Protect("GET /v1/dungeon-parties", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		parties, err := listDungeonParties(r.Context(), s.Store.DB(), user.ID)
		at := time.Now()
		parties = slices.DeleteFunc(parties, func(party DungeonParty) bool {
			activity, found := s.activity(party.Activity)
			return !found || activity.Dungeon == nil || !party.Started && !activity.Dungeon.Schedule.Allows(at)
		})
		return httpjson.OK(w, parties, err)
	})
	routes.Protect("POST /v1/dungeon-parties/{party}/accept", s.acceptDungeonParty)
	routes.ProtectRoom("POST /v1/rooms/{room}/dungeon-parties", s.inviteDungeonParty)
	routes.ProtectRoom("PUT /v1/rooms/{room}/dungeon-parties/{party}/ready", s.readyDungeonParty)
	routes.ProtectRoom("DELETE /v1/rooms/{room}/dungeon-parties/{party}/members/{account}", s.removeDungeonPartyMember)
	routes.ProtectRoom("POST /v1/rooms/{room}/dungeon-parties/{party}/start", s.startDungeonParty)
	routes.ProtectRoom("PUT /v1/rooms/{room}/dungeons/{activity}/unlock", s.unlockDungeon)
	routes.ProtectRoom("PUT /v1/rooms/{room}/dungeon-objective", s.interactDungeon)
	routes.Protect("PUT /v1/rooms/{room}/dungeon-parties/{party}/enter", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		return s.enterDungeonParty(w, r, user, routes)
	})
	routes.Protect("PUT /v1/rooms/{room}/activity-exit", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		return s.exitActivity(w, r, user, routes)
	})
}

func (s *Service) acceptDungeonParty(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	ctx, id := r.Context(), r.PathValue("party")
	if !keys.Valid(id, 64) {
		return postgres.ErrInvalid
	}
	result, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (DungeonParty, error) {
		if err := identity.LockAccounts(ctx, tx, user.ID); err != nil {
			return DungeonParty{}, err
		}
		if err := identity.LockGameSession(ctx, tx, user); err != nil {
			return DungeonParty{}, err
		}
		party, err := lockDungeonParty(ctx, tx, id, user.ID)
		if err != nil {
			return DungeonParty{}, err
		}
		if party.member(user.ID).Accepted {
			return party, nil
		}
		at := time.Now()
		if party.Started || party.EndedAt != nil || !at.Before(party.ReadyUntil) {
			return DungeonParty{}, postgres.ErrConflict
		}
		activity, found := s.activity(party.Activity)
		if !found || activity.Dungeon == nil {
			return DungeonParty{}, postgres.ErrNotFound
		}
		if !activity.Dungeon.Schedule.Allows(at) {
			return DungeonParty{}, errDungeonClosed
		}
		if err := s.checkDungeonMember(ctx, tx, activity, user.ID, at); err != nil {
			return DungeonParty{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE dungeon_party_members SET accepted_at=statement_timestamp()
			WHERE party_id=$1 AND account_id=$2`, id, user.ID); err != nil {
			return DungeonParty{}, err
		}
		return readDungeonParty(ctx, tx, id, user.ID)
	})
	return httpjson.OK(w, result, err)
}

func (s *Service) inviteDungeonParty(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	var input struct {
		Character string   `json:"character_id"`
		Activity  string   `json:"activity"`
		Entrance  string   `json:"entrance"`
		Guests    []string `json:"guests"`
	}
	request := r.Header.Get("Idempotency-Key")
	if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Character, 64) || !keys.Valid(request, 96) {
		return postgres.ErrInvalid
	}
	activity, found := s.activity(input.Activity)
	if !found || activity.WorldPartyCapacity == 0 {
		return postgres.ErrNotFound
	}
	if !activity.Dungeon.Schedule.Allows(time.Now()) {
		return errDungeonClosed
	}
	entrance, found := activity.Dungeon.Entrance(input.Entrance)
	if !found || len(input.Guests) == 0 || len(input.Guests) >= activity.WorldPartyCapacity {
		return postgres.ErrInvalid
	}
	members := make([]DungeonPartyMember, 0, 1+len(input.Guests))
	members = append(members, DungeonPartyMember{Account: user.ID})
	for _, guest := range input.Guests {
		if !keys.Valid(guest, 64) || slices.ContainsFunc(members, func(m DungeonPartyMember) bool { return m.Account == guest }) {
			return postgres.ErrInvalid
		}
		members = append(members, DungeonPartyMember{Account: guest})
	}
	slices.SortFunc(members, func(a, b DungeonPartyMember) int {
		return cmp.Compare(a.Account, b.Account)
	})
	ctx, room := r.Context(), r.PathValue("room")
	var party DungeonParty
	err := s.withDungeonEntrance(ctx, room, user, input.Character, entrance, func(tx *sql.Tx, seat ExplorationSeat) error {
		position := seat.Observation()
		if position.Owner != user.ID {
			return identity.ErrForbidden
		}
		if err := s.checkDungeonMember(ctx, tx, activity, user.ID, time.Now()); err != nil {
			return err
		}
		// The invite roster belongs to the world. A guest's confirmation
		// still fences the actual seat and game session.
		nearby := s.ActivityRooms.ConnectedPersonalWorldAccounts(position.WorldID)
		for _, guest := range input.Guests {
			if !slices.Contains(nearby, guest) {
				return identity.ErrForbidden
			}
		}
		created, err := insertDungeonParty(ctx, tx, DungeonParty{ID: rand.Text(), Owner: user.ID, World: position.WorldID,
			SourceRoom: room, SourceMap: position.Mode, SourceEpoch: epochKey(seat.AuthorityEpoch()),
			Activity: activity.Key, Entrance: entrance.Key, Members: members}, request)
		party = created
		return err
	})
	return httpjson.OK(w, party, err)
}

type dungeonReadyInput struct {
	Character string            `json:"character_id"`
	Ready     *bool             `json:"ready"`
	Lineup    *DungeonSelection `json:"lineup,omitempty"`
}

func (s *Service) readyDungeonParty(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	var input dungeonReadyInput
	if err := httpjson.Read(w, r, &input); err != nil || input.Ready == nil || !keys.Valid(input.Character, 64) || !*input.Ready && input.Lineup != nil {
		return postgres.ErrInvalid
	}
	ctx, room := r.Context(), r.PathValue("room")
	party, activity, _, err := s.dungeonPartyEntry(ctx, r.PathValue("party"), "", user.ID)
	if err != nil {
		return err
	}
	held, err := s.ActivityRooms.CharacterRoom(ctx, input.Character)
	if err != nil {
		return err
	}
	if room != held.ID && room != party.SourceRoom {
		return postgres.ErrNotFound
	}
	var updated DungeonParty
	err = s.withDungeonMember(ctx, held.ID, user, input.Character, nil, func(tx *sql.Tx, seat ExplorationSeat) error {
		if err := s.authorizeDungeonPreparationMap(ctx, tx, party, seat.Observation()); err != nil {
			return err
		}
		current, err := lockActiveDungeonParty(ctx, tx, party.ID, user.ID)
		if err != nil {
			return err
		}
		if current.Started {
			return postgres.ErrConflict
		}
		if !current.member(user.ID).Accepted {
			return errDungeonInvitePending
		}
		if !activity.Dungeon.Schedule.Allows(time.Now()) {
			return errDungeonClosed
		}
		var character string
		var formation json.RawMessage
		if *input.Ready {
			if err := s.checkDungeonMember(ctx, tx, activity, user.ID, time.Now()); err != nil {
				return err
			}
			character = input.Character
			if ready := current.member(user.ID).Character; ready != "" {
				if ready != character {
					return postgres.ErrConflict
				}
				updated = current
				return nil
			}
			if err := formations.LockSaveTx(ctx, tx, user.ID); err != nil {
				return err
			}
			formation, err = s.captureDungeonFormation(ctx, tx, activity, user.ID, input.Lineup)
			if err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE dungeon_party_members SET character_id=NULLIF($3,''),ready_formation=$4::jsonb
			WHERE party_id=$1 AND account_id=$2`, party.ID, user.ID, character, formation); err != nil {
			return err
		}
		updated, err = readDungeonParty(ctx, tx, party.ID, user.ID)
		return err
	})
	return httpjson.OK(w, updated, err)
}

func (s *Service) removeDungeonPartyMember(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	ctx, room := r.Context(), r.PathValue("room")
	party, _, entrance, err := s.dungeonPartyEntry(ctx, r.PathValue("party"), room, user.ID)
	if err != nil {
		return err
	}
	guest := r.PathValue("account")
	if party.Owner != user.ID || guest == user.ID || !keys.Valid(guest, 64) {
		return identity.ErrForbidden
	}
	save, err := readPlayerSave(ctx, s.Store.DB(), user.ID)
	if err != nil {
		return err
	}
	var updated DungeonParty
	err = s.withDungeonEntrance(ctx, room, user, save.ProtagonistID, entrance, func(tx *sql.Tx, seat ExplorationSeat) error {
		current, err := lockEntranceParty(ctx, tx, party, seat, user.ID)
		if err != nil {
			return err
		}
		if current.Started {
			return postgres.ErrConflict
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM dungeon_party_members WHERE party_id=$1 AND account_id=$2`, party.ID, guest); err != nil {
			return err
		}
		updated, err = readDungeonParty(ctx, tx, party.ID, user.ID)
		return err
	})
	return httpjson.OK(w, updated, err)
}

func (s *Service) startDungeonParty(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	var input passagePlayer
	if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Character, 64) {
		return postgres.ErrInvalid
	}
	ctx, room := r.Context(), r.PathValue("room")
	party, activity, entrance, err := s.dungeonPartyEntry(ctx, r.PathValue("party"), room, user.ID)
	if err != nil {
		return err
	}
	if party.Owner != user.ID {
		return identity.ErrForbidden
	}
	err = s.withDungeonEntrance(ctx, room, user, input.Character, entrance, func(tx *sql.Tx, seat ExplorationSeat) error {
		current, err := lockEntranceParty(ctx, tx, party, seat, user.ID)
		if err != nil {
			return err
		}
		if current.Started {
			party = current
			return nil
		}
		at := time.Now()
		if !activity.Dungeon.Schedule.Allows(at) {
			return errDungeonClosed
		}
		if len(current.Members) < 2 {
			return errDungeonPartyNotReady
		}
		for _, member := range current.Members {
			if !member.Accepted || member.Character == "" {
				return errDungeonPartyNotReady
			}
			if err := s.checkDungeonMember(ctx, tx, activity, member.Account, at); err != nil {
				return err
			}
			held, err := s.ActivityRooms.CharacterRoom(ctx, member.Character)
			if err != nil {
				return errDungeonPartyNotReady
			}
			if s.enabledHomes[held.Mode] {
				currentSeat, err := admission.ReadEnteredCharacterVisitTx(ctx, tx, member.Account, member.Character)
				if err != nil || currentSeat.Room != held.ID || currentSeat.Mode != held.Mode || currentSeat.World != held.WorldID {
					return errDungeonPartyNotReady
				}
				if _, err := s.homeLandingAt(ctx, tx, currentSeat.World, currentSeat.Owner, currentSeat.Mode, ""); err != nil {
					return err
				}
				continue
			}
			if err := s.Exploration.WithMember(held.ID, identity.Identity{Account: identity.Account{ID: member.Account}}, member.Character, func(seat ExplorationSeat) error {
				return s.authorizeDungeonPartyMap(ctx, tx, current, seat.Observation())
			}); err != nil {
				return errDungeonPartyNotReady
			}
		}
		deadline := at.Add(activity.Dungeon.LoadTimeout())
		if _, err := tx.ExecContext(ctx, `UPDATE dungeon_parties SET started=TRUE,
			ready_until=$2,check_after=$2 WHERE id=$1`, current.ID, deadline); err != nil {
			return err
		}
		party, err = readDungeonParty(ctx, tx, current.ID, user.ID)
		return err
	})
	if err != nil {
		return err
	}
	instance, err := s.ActivityRooms.OpenLinkedActivity(ctx, room, party.Owner, party.Activity, "dungeon-"+party.ID,
		len(party.Members), party.ReadyUntil)
	if err != nil {
		return err
	}
	if instance.ParentRoom != room || instance.Owner != party.Owner || instance.Personal ||
		instance.WorldID != "" || instance.Mode != party.Activity || instance.Capacity != len(party.Members) {
		return postgres.ErrConflict
	}
	party.ActivityRoom = instance.ID
	return httpjson.OK(w, party, assignDungeonPartyRoom(ctx, s.Store.DB(), party.ID, instance.ID))
}

func (s *Service) dungeonPartyEntry(ctx context.Context, id, room, account string) (DungeonParty, Activity, DungeonEntrance, error) {
	if s.ActivityRooms == nil || !keys.Valid(id, 64) {
		return DungeonParty{}, Activity{}, DungeonEntrance{}, postgres.ErrNotFound
	}
	party, err := readDungeonParty(ctx, s.Store.DB(), id, account)
	if err != nil {
		return DungeonParty{}, Activity{}, DungeonEntrance{}, err
	}
	activity, found := s.activity(party.Activity)
	if !found || activity.WorldPartyCapacity == 0 || room != "" && party.SourceRoom != room || party.EndedAt != nil {
		return DungeonParty{}, Activity{}, DungeonEntrance{}, postgres.ErrNotFound
	}
	if !party.Started && !activity.Dungeon.Schedule.Allows(time.Now()) {
		return DungeonParty{}, Activity{}, DungeonEntrance{}, errDungeonClosed
	}
	entrance, found := activity.Dungeon.Entrance(party.Entrance)
	if !found || entrance.Map != party.SourceMap {
		return DungeonParty{}, Activity{}, DungeonEntrance{}, postgres.ErrNotFound
	}
	return party, activity, entrance, nil
}

func lockEntranceParty(ctx context.Context, tx *sql.Tx, party DungeonParty, seat ExplorationSeat, account string) (DungeonParty, error) {
	position := seat.Observation()
	if position.ID != party.SourceRoom || position.WorldID != party.World || position.Owner != party.Owner ||
		epochKey(seat.AuthorityEpoch()) != party.SourceEpoch {
		return DungeonParty{}, identity.ErrForbidden
	}
	return lockActiveDungeonParty(ctx, tx, party.ID, account)
}

func lockActiveDungeonParty(ctx context.Context, tx *sql.Tx, party, account string) (DungeonParty, error) {
	current, err := lockDungeonParty(ctx, tx, party, account)
	if err != nil {
		return DungeonParty{}, err
	}
	if current.EndedAt != nil || !time.Now().Before(current.ReadyUntil) {
		return DungeonParty{}, postgres.ErrConflict
	}
	return current, nil
}

func (s *Service) authorizeDungeonPartyMap(ctx context.Context, db worldStateReader, party DungeonParty, member RoomObservation) error {
	if !member.HasActor || !member.Personal || member.WorldID != party.World || member.Owner != party.Owner {
		return identity.ErrForbidden
	}
	world, err := readMainWorld(ctx, db, party.Owner, party.World)
	if err != nil {
		return err
	}
	if !s.inMainWorldMap(world.Mode, member.Mode) {
		return identity.ErrForbidden
	}
	return nil
}

func (s *Service) authorizeDungeonPreparationMap(ctx context.Context, db worldStateReader, party DungeonParty, member RoomObservation) error {
	if s.enabledHomes[member.Mode] && member.HasActor && member.Personal {
		_, err := s.homeLandingAt(ctx, db, member.WorldID, member.Owner, member.Mode, "")
		return err
	}
	return s.authorizeDungeonPartyMap(ctx, db, party, member)
}

func (s *Service) withDungeonEntrance(ctx context.Context, room string, caller identity.Identity, character string,
	entrance DungeonEntrance, run func(*sql.Tx, ExplorationSeat) error) error {
	return s.withDungeonMember(ctx, room, caller, character, func(member RoomObservation) error {
		if member.Mode != entrance.Map {
			return identity.ErrForbidden
		}
		reach, err := s.dungeonEntranceReach(ctx, member, entrance)
		if err != nil {
			return err
		}
		if !reach(member.Actor) {
			return errInteractionOutOfRange
		}
		return nil
	}, run)
}

func (s *Service) withDungeonMember(ctx context.Context, room string, caller identity.Identity, character string,
	check func(RoomObservation) error, run func(*sql.Tx, ExplorationSeat) error) error {
	if s.ActivityRooms == nil || s.Exploration == nil {
		return postgres.ErrNotFound
	}
	return s.Exploration.WithMember(room, caller, character, func(seat ExplorationSeat) error {
		member := seat.Observation()
		if !member.HasActor || !member.Personal {
			return identity.ErrForbidden
		}
		if check != nil {
			if err := check(member); err != nil {
				return err
			}
		}
		_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
			if _, err := seat.LockCharacter(ctx, tx); err != nil {
				return struct{}{}, err
			}
			save, err := readPlayerSave(ctx, tx, caller.ID)
			if err != nil {
				return struct{}{}, err
			}
			if save.ProtagonistID != character {
				return struct{}{}, identity.ErrForbidden
			}
			if err := s.requireDungeonQuestProgress(ctx, tx, caller.ID); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, run(tx, seat)
		})
		return err
	})
}

func (s *Service) requireDungeonQuestProgress(ctx context.Context, db questReader, account string) error {
	cursors, err := readQuestCursors(ctx, db, account)
	if err != nil {
		return err
	}
	for _, quest := range s.quests {
		cursor := cursors[quest.Key]
		if !cursor.Completed && (quest.Required || quest.Kind == "main" && cursor.Entered) {
			return errQuestActivity
		}
	}
	return nil
}

func (s *Service) dungeonEntranceReach(ctx context.Context, member RoomObservation, entrance DungeonEntrance) (func(netcode.ActorState) bool, error) {
	reach, err := s.dungeonPointReach(ctx, s.layouts[entrance.Map], member)
	if err != nil {
		return nil, err
	}
	return func(actor netcode.ActorState) bool { return reach(actor, entrance.Position, entrance.Radius) }, nil
}

func (s *Service) dungeonPointReach(ctx context.Context, layout *exploration.Layout, member RoomObservation) (
	func(netcode.ActorState, spatial.Point, int32) bool, error) {
	if layout == nil {
		return nil, postgres.ErrNotFound
	}
	reachable, err := interactionReachability(ctx, s.Store.DB(), layout, member)
	if err != nil {
		return nil, err
	}
	return func(actor netcode.ActorState, point spatial.Point, radius int32) bool {
		return layout.CanInteractAt(actor, point, radius) && reachable(actor, point)
	}, nil
}

func epochKey(epoch uint64) string { return fmt.Sprintf("%016x", epoch) }
