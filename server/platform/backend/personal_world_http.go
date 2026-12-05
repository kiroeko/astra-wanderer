package backend

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

var errPersonalWorldRecovering = &HTTPError{Status: http.StatusConflict, Code: "world_recovering",
	Message: "waiting for the previous world host to release authority"}

type personalJoinRequest struct {
	Character string `json:"character_id"`
	Room      string `json:"room_id,omitempty"`
}

func (a *API) registerPersonalWorldRoutes(persistentGrants bool) {
	const base = "/v1/personal-worlds"
	a.Protect("GET "+base, func(w http.ResponseWriter, r *http.Request, user Identity) error {
		worlds, err := a.store.listPersonalWorlds(r.Context(), user.ID)
		return Respond(w, worlds, err)
	})
	a.Protect("GET "+base+"/maps", a.listPersonalMaps)
	a.Protect("POST "+base+"/{mode}/open", a.openOwnPersonalWorld)
	a.Protect("POST "+base+"/{world}/visit", a.visitPersonalWorld)
	a.Protect("POST "+base+"/{world}/recover", a.recoverPersonalWorld)
	if persistentGrants {
		a.Protect("POST "+base+"/{mode}/party/share", a.sharePartyPersonalWorld)
		a.Protect("POST "+base+"/{mode}/party/visit", a.visitPartyPersonalWorld)
		a.Protect("PUT "+base+"/{world}/visitors/{account}", a.setPersonalVisitor)
		a.Protect("DELETE "+base+"/{world}/visitors/{account}", a.removePersonalVisitor)
	}
	a.Protect("DELETE "+base+"/{world}/presence/{character}", a.leavePersonalWorld)
	a.Protect("PUT "+base+"/{world}/visit-policy", a.setWorldVisitPolicy)
	a.Protect("PUT "+base+"/{world}/visit-requests/{account}", a.resolveWorldVisitRequest)
	a.Protect("DELETE "+base+"/{world}/visit-requests", a.cancelWorldVisitRequest)
	const mapPath = base + "/{world}/maps/{map}"
	a.Protect("GET "+mapPath+"/visit-policy", a.readMapVisitPolicy)
	a.Protect("PUT "+mapPath+"/visit-policy", a.setMapVisitPolicy)
	a.Protect("PUT "+mapPath+"/visit-requests/{account}", a.resolveWorldVisitRequest)
	a.Protect("DELETE "+mapPath+"/visit-requests", a.cancelWorldVisitRequest)
	a.Protect("PUT "+mapPath+"/editors/{account}", a.setMapEditor)
}

func (a *API) personalJoinInput(w http.ResponseWriter, r *http.Request, user Identity, recover bool) (Character, string, error) {
	var input personalJoinRequest
	if r.URL.RawQuery != "" || ReadJSON(w, r, &input) != nil || !ValidKey(input.Character, 64) ||
		recover && !ValidKey(input.Room, 64) || !recover && input.Room != "" {
		return Character{}, "", ErrInvalid
	}
	character, err := a.store.Character(r.Context(), user.ID, input.Character)
	character.roomAccess = roomAccessFor(user)
	return character, input.Room, err
}

func (a *API) openOwnPersonalWorld(w http.ResponseWriter, r *http.Request, user Identity) error {
	character, _, err := a.personalJoinInput(w, r, user, false)
	if err != nil {
		return err
	}
	grant, err := a.rooms.openOwnedWorld(r.Context(), user, character, r.PathValue("mode"), "")
	return Respond(w, grant, err)
}

// OpenOwnedWorld opens the caller's saved world using the usual visit and seat rules.
func (r *Rooms) OpenOwnedWorld(ctx context.Context, user Identity, character, mode string) (admission.Grant, error) {
	profile, err := r.store.Character(ctx, user.ID, character)
	if err != nil {
		return admission.Grant{}, err
	}
	profile.roomAccess = roomAccessFor(user)
	return r.openOwnedWorld(ctx, user, profile, mode, "")
}

func (r *Rooms) openOwnedWorld(ctx context.Context, user Identity, character Character, modeKey, mapKey string) (admission.Grant, error) {
	mode := r.modes[modeKey]
	if !mode.PersonalWorld || mode.Parent != "" {
		return admission.Grant{}, ErrNotFound
	}
	saved, err := r.openPersonalWorld(ctx, user.ID, mode)
	if err != nil {
		return admission.Grant{}, err
	}
	world, err := r.store.personalWorld(ctx, saved.ID, user.ID)
	if err != nil {
		return admission.Grant{}, err
	}
	return r.joinPersonalWorld(ctx, world, user, character, "", mapKey, nil, false)
}

// OpenOwnedWorldMap resumes a trusted gameplay checkpoint on a secondary map.
// Ordinary map travel still uses a portal and the linked transfer path.
func (r *Rooms) OpenOwnedWorldMap(ctx context.Context, user Identity, character, mapKey string) (admission.Grant, error) {
	child := r.modes[mapKey]
	if !child.PersonalWorld || child.Parent == "" {
		return admission.Grant{}, ErrNotFound
	}
	profile, err := r.store.Character(ctx, user.ID, character)
	if err != nil {
		return admission.Grant{}, err
	}
	profile.roomAccess = roomAccessFor(user)
	return r.openOwnedWorld(ctx, user, profile, child.Parent, mapKey)
}

func (a *API) visitPersonalWorld(w http.ResponseWriter, r *http.Request, user Identity) error {
	return a.joinPersonalWorld(w, r, user, false)
}

func (a *API) recoverPersonalWorld(w http.ResponseWriter, r *http.Request, user Identity) error {
	return a.joinPersonalWorld(w, r, user, true)
}

// VisitSavedWorld uses a gameplay-resolved world and the usual admission rules.
// A nonempty map key selects its independent visit scope.
func (r *Rooms) VisitSavedWorld(ctx context.Context, user Identity, characterKey, worldID, mapKey string) (admission.Grant, error) {
	var world PersonalWorld
	var err error
	if mapKey == "" {
		world, err = r.store.readPersonalWorld(ctx, worldID)
	} else {
		world, err = r.personalMap(ctx, worldID, mapKey)
	}
	if err != nil {
		return admission.Grant{}, err
	}
	character, err := r.store.Character(ctx, user.ID, characterKey)
	if err != nil {
		return admission.Grant{}, err
	}
	character.roomAccess = roomAccessFor(user)
	return r.joinPersonalWorld(ctx, world, user, character, "", mapKey, nil, false)
}

// VisitSavedWorldAt uses a placement selected by game rules. Client-facing
// reservation routes have no authority to supply this position.
func (r *Rooms) VisitSavedWorldAt(ctx context.Context, user Identity, characterKey, worldID, mapKey string,
	position worlds.PersonalPosition) (admission.Grant, error) {
	return r.visitSavedWorldAt(ctx, user, characterKey, worldID, mapKey, position, false)
}

// ResumeVisitAt is for an activity that has reauthorized the member's previous visit.
func (r *Rooms) ResumeVisitAt(ctx context.Context, user Identity, characterKey, worldID, mapKey string,
	position worlds.PersonalPosition) (admission.Grant, error) {
	return r.visitSavedWorldAt(ctx, user, characterKey, worldID, mapKey, position, true)
}

func (r *Rooms) visitSavedWorldAt(ctx context.Context, user Identity, characterKey, worldID, mapKey string,
	position worlds.PersonalPosition, continuing bool) (admission.Grant, error) {
	world, err := r.store.readPersonalWorld(ctx, worldID)
	if err != nil {
		return admission.Grant{}, err
	}
	character, err := r.store.Character(ctx, user.ID, characterKey)
	if err != nil {
		return admission.Grant{}, err
	}
	character.roomAccess = roomAccessFor(user)
	if mapKey == world.Mode {
		mapKey = ""
	}
	return r.joinPersonalWorld(ctx, world, user, character, "", mapKey, &position, continuing)
}

func (r *Rooms) DepartEnteredWorld(ctx context.Context, user Identity, character string, seat admission.WorldSeat) error {
	departure, err := InTx(ctx, r.store, func(tx *sql.Tx) (admission.VisitDeparture, error) {
		if err := lockGameSession(ctx, tx, user); err != nil {
			return admission.VisitDeparture{}, err
		}
		return admission.CancelEnteredVisitSeatTx(ctx, tx, seat, character, user.ID, user.SessionID)
	})
	if err != nil {
		return err
	}
	return r.releaseWorldDeparture(ctx, seat.World, departure)
}

func (a *API) joinPersonalWorld(w http.ResponseWriter, r *http.Request, user Identity, recover bool) error {
	worldID := r.PathValue("world")
	if !ValidKey(worldID, 64) {
		return ErrInvalid
	}
	character, oldRoom, err := a.personalJoinInput(w, r, user, recover)
	if err != nil {
		return err
	}
	if oldRoom != "" {
		if err := admission.CheckVisitEnded(r.Context(), a.store.db, worldID, oldRoom, character.ID, user.SessionID); err != nil {
			return err
		}
	}
	var world PersonalWorld
	if recover {
		world, err = a.store.readPersonalWorld(r.Context(), worldID)
	} else {
		world, err = a.store.personalWorld(r.Context(), worldID, user.ID)
	}
	if err != nil {
		return err
	}
	if a.worldVisitApproved != nil && oldRoom == "" && world.Owner != user.ID {
		return ErrForbidden
	}
	grant, err := a.rooms.joinPersonalWorld(r.Context(), world, user, character, oldRoom, "", nil, false)
	return Respond(w, grant, err)
}

func (r *Rooms) joinPersonalWorld(ctx context.Context, world PersonalWorld, user Identity, character Character,
	oldRoom, mapKey string, position *worlds.PersonalPosition, continuing bool) (admission.Grant, error) {
	mode := r.modes[world.Mode]
	if !mode.PersonalWorld || mode.Parent != "" {
		return admission.Grant{}, ErrNotFound
	}
	var membership worldMembership
	var err error
	if oldRoom != "" {
		membership, err = r.store.recoverPersonalVisit(ctx, world.ID, user, character.ID, oldRoom)
		if err != nil {
			return admission.Grant{}, err
		}
		mapKey = membership.MapKey
		if mode.RecoverPersonalLanding != nil {
			recoveryMap, point, err := mode.RecoverPersonalLanding(ctx, world.ID, world.Owner, user.ID)
			if err != nil {
				return admission.Grant{}, err
			}
			if recoveryMap != "" {
				mapKey, position = recoveryMap, point
			}
		}
	}
	if mapKey == world.Mode {
		mapKey = ""
	}
	destinationMode := mode
	if mapKey != "" {
		destinationMode = r.modes[mapKey]
		if destinationMode.Parent != world.Mode || !destinationMode.PersonalWorld {
			return admission.Grant{}, ErrNotFound
		}
	}
	scope := destinationMode.visitScope()
	if oldRoom != "" && world.Owner != user.ID && scope != membership.MapKey {
		return admission.Grant{}, ErrForbidden
	}
	if scope == "" && world.Owner != user.ID && !world.VisitsOpen && oldRoom == "" {
		return admission.Grant{}, admission.ErrVisitsClosed
	}
	if destinationMode.RequireOnlineOwnerForVisitors && world.Owner != user.ID {
		switch {
		case oldRoom != "" || continuing:
			err = admission.RequireOwnerForContinuingVisit(ctx, r.store.db, world.ID, world.Owner)
		default:
			err = admission.RequireOnlineOwner(ctx, r.store.db, world.Owner)
		}
		if err != nil {
			return admission.Grant{}, err
		}
	}
	if oldRoom == "" {
		if world.Owner == user.ID {
			scope = ""
		}
		membership, err = r.beginPersonalVisit(ctx, world.ID, user, character.ID, scope)
		if err != nil {
			return admission.Grant{}, err
		}
	}
	if oldRoom != "" {
		if _, err := r.lookup(ctx, oldRoom); err == nil {
			return admission.Grant{}, errPersonalWorldRecovering
		} else if !errors.Is(err, ErrNotFound) && !errors.Is(err, roomdirectory.ErrNotFound) {
			return admission.Grant{}, err
		}
	}
	name := mode.Name
	if !validName(name) {
		name = mode.Key
	}
	view, err := r.Create(ctx, world.Owner, roomdirectory.CreateRoom{Name: name, Mode: mode.Key, Unlisted: true, Personal: true}, "")
	if err != nil {
		return admission.Grant{}, personalRecoveryError(err, oldRoom)
	}
	if view.WorldID != world.ID || !view.Personal {
		return admission.Grant{}, ErrConflict
	}
	if view.ID == oldRoom {
		return admission.Grant{}, errPersonalWorldRecovering
	}
	if mapKey != "" {
		view, err = r.linkedRoom(ctx, view, mapKey)
		if err != nil {
			return admission.Grant{}, err
		}
	}
	membership.Position = position
	membership.Continued = continuing
	grants, err := r.reserveHostedPersonal(ctx, view, []Character{character}, nil, &membership.personalReservation)
	if err != nil {
		return admission.Grant{}, personalRecoveryError(err, oldRoom)
	}
	return grants[0], nil
}

func (r *Rooms) beginPersonalVisit(ctx context.Context, world string, user Identity, character, mapKey string) (worldMembership, error) {
	if r.directory == nil {
		release, err := r.lockCharacterTransitions(ctx, true, character)
		if err != nil {
			return worldMembership{}, err
		}
		defer release()
		placed := r.placementOf(character)
		if placed.room != nil && (placed.personalWorld != world || placed.visitMap != mapKey || placed.access.Session != user.SessionID) {
			for _, member := range placed.room.Members() {
				if member.Principal == character {
					return worldMembership{}, ErrConflict
				}
			}
		}
	}
	return r.store.beginPersonalVisit(ctx, world, user, character, mapKey)
}

func personalRecoveryError(err error, oldRoom string) error {
	if oldRoom != "" && (errors.Is(err, roomdirectory.ErrUnavailable) || errors.Is(err, netcode.ErrRoomBusy) || errors.Is(err, ErrConflict)) {
		return errPersonalWorldRecovering
	}
	return err
}

func (a *API) setPersonalVisitor(w http.ResponseWriter, r *http.Request, user Identity) error {
	var input struct {
		CanEdit *bool `json:"can_edit"`
	}
	if ReadJSON(w, r, &input) != nil || input.CanEdit == nil {
		return ErrInvalid
	}
	return a.changePersonalVisitor(w, r, user, input.CanEdit)
}

func (a *API) removePersonalVisitor(w http.ResponseWriter, r *http.Request, user Identity) error {
	return a.changePersonalVisitor(w, r, user, nil)
}

func (a *API) changePersonalVisitor(w http.ResponseWriter, r *http.Request, user Identity, edit *bool) error {
	world, visitor := r.PathValue("world"), r.PathValue("account")
	if !ValidKey(world, 64) || !ValidKey(visitor, 64) || user.ID == visitor || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	departures, err := a.store.changePersonalVisitor(r.Context(), world, user.ID, visitor, edit)
	if err != nil {
		return err
	}
	for _, departure := range departures {
		if err := a.rooms.releaseWorldDeparture(r.Context(), world, departure); err != nil {
			return err
		}
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) leavePersonalWorld(w http.ResponseWriter, r *http.Request, user Identity) error {
	world, character := r.PathValue("world"), r.PathValue("character")
	if !ValidKey(world, 64) || !ValidKey(character, 64) || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	if _, err := a.store.Character(r.Context(), user.ID, character); err != nil {
		return err
	}
	departure, err := a.store.cancelPersonalPresence(r.Context(), world, character, user)
	if err != nil {
		return err
	}
	if err := a.rooms.releaseWorldDeparture(r.Context(), world, departure); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (r *Rooms) releaseWorldDeparture(ctx context.Context, world string, departure worldDeparture) error {
	if departure.Room == "" {
		return nil
	}
	view, err := r.lookup(ctx, departure.Room)
	if errors.Is(err, ErrNotFound) || errors.Is(err, roomdirectory.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !view.Personal || view.WorldID != world {
		return nil
	}
	if view.Node.ID == r.node.ID {
		return r.leaveCancelledPersonalSeat(ctx, departure.Room, departure.Character, world)
	}
	_, err = hostCall[struct{}](ctx, r.directory, view.Node, http.MethodDelete,
		"/internal/v1/rooms/"+departure.Room+"/personal-members/"+departure.Character+"/"+world, nil)
	if errors.Is(err, ErrNotFound) || errors.Is(err, roomdirectory.ErrNotFound) {
		return nil
	}
	return err
}
