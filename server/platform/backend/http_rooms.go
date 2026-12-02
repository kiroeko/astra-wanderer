package backend

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	roomhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/rooms"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func (a *API) registerRoomRoutes(persistentWorldGrants bool) error {
	discovery := roomhttp.Discovery{
		Search: func(ctx context.Context, viewer string, query roomdirectory.SearchQuery) ([]roomdirectory.RoomView, error) {
			if query.PublicOnly {
				rooms, _, err := a.rooms.readPublicRoomDirectory(ctx, query, nil)
				return rooms, err
			}
			return a.rooms.search(ctx, viewer, query)
		},
		Page:   a.rooms.searchRoomPage,
		Lookup: a.rooms.lookupBatch,
		Get: func(ctx context.Context, viewer, roomID string) (roomdirectory.RoomView, error) {
			room, err := a.rooms.lookup(ctx, roomID)
			if err == nil && room.Personal {
				err = a.rooms.authorizePersonalRoomRead(ctx, room, viewer)
			}
			return room, err
		},
	}
	operations := roomhttp.DiscoveryOperations{
		Search: bindGameOperation[RoomListHookInput, []roomdirectory.RoomView](a, "rooms.list"),
		Page:   bindGameOperation[RoomPageHookInput, roomdirectory.RoomSearchPage](a, "rooms.list_page"),
		Lookup: bindGameOperation[RoomLookupHookInput, []roomdirectory.RoomView](a, "rooms.lookup"),
		Get:    bindGameOperation[RoomTargetHookInput, roomdirectory.RoomView](a, "rooms.get"),
	}
	if err := roomhttp.RegisterDiscovery(a.Protect, discovery, operations); err != nil {
		return err
	}
	if err := roomhttp.RegisterModes(a.Protect, a.rooms.Modes); err != nil {
		return err
	}
	if err := a.rooms.registerPlayerAdmission(a.Protect, a.store.db, a.RouteRoom); err != nil {
		return err
	}
	a.registerPersonalWorldRoutes(persistentWorldGrants)
	return nil
}

// RegisterPlayerAdmission mounts the production public-room lifecycle using
// the host's authenticated player policy. A combined host can omit forwarding.
func (r *Rooms) RegisterPlayerAdmission(player httpapi.Player, forward roomhttp.Forward) error {
	if r == nil || r.store == nil {
		return ErrInvalid
	}
	return r.registerPlayerAdmission(player, r.store.db, forward)
}

func (r *Rooms) registerPlayerAdmission(player httpapi.Player, db *sql.DB, forward roomhttp.Forward) error {
	if err := roomhttp.RegisterCreation(player, func(ctx context.Context, owner string, request roomdirectory.CreateRoom, key string) (roomdirectory.RoomView, error) {
		if err := r.requireDirectPlayerEntry(request.Mode); err != nil {
			return roomdirectory.RoomView{}, err
		}
		return r.Create(ctx, owner, request, key)
	}); err != nil {
		return err
	}
	entry := roomEntry{rooms: r, load: func(ctx context.Context, account, id string) (Character, error) {
		return characterResult(characters.ReadOwned(ctx, db, account, id))
	}}
	if err := roomhttp.RegisterSeats(player, entry, forward); err != nil {
		return err
	}
	if err := roomhttp.RegisterJoin(player, entry); err != nil {
		return err
	}
	if err := roomhttp.RegisterClose(player, func(ctx context.Context, room, owner string) error {
		if err := r.requireDirectPlayerRoom(ctx, room); err != nil {
			return err
		}
		return r.Close(ctx, room, owner, false)
	}, forward); err != nil {
		return err
	}
	seats := admission.NewSeats(db)
	return roomhttp.RegisterReconnect(player, func(ctx context.Context, user Identity, room, participant string) (admission.SeatLocation, error) {
		location, err := seats.Locate(ctx, room, participant, user.ID, user.SessionID, checkpointLeaseLagSeconds)
		return location, seatError(err)
	})
}

func (r *Rooms) requireDirectPlayerEntry(mode string) error {
	rule, found := r.modes[mode]
	if !found {
		return ErrInvalid
	}
	if rule.PlayerEntry != DirectPlayerRoom {
		return ErrForbidden
	}
	return nil
}

func (r *Rooms) requireDirectPlayerRoom(ctx context.Context, id string) error {
	room, err := r.lookup(ctx, id)
	if err != nil {
		return err
	}
	return r.requireDirectPlayerEntry(room.Mode)
}

type roomEntry struct {
	rooms *Rooms
	load  func(ctx context.Context, owner, character string) (Character, error)
}

func (e roomEntry) character(ctx context.Context, user Identity, participant string) (Character, error) {
	character, err := e.load(ctx, user.ID, participant)
	if err == nil {
		character.roomAccess = roomAccessFor(user)
	}
	return character, err
}

func (e roomEntry) Reserve(ctx context.Context, user Identity, room, participant string) (admission.Grant, error) {
	if err := e.rooms.requireDirectPlayerRoom(ctx, room); err != nil {
		return admission.Grant{}, err
	}
	character, err := e.character(ctx, user, participant)
	if err != nil {
		return admission.Grant{}, err
	}
	grants, err := e.rooms.Reserve(ctx, room, []Character{character})
	if err != nil {
		return admission.Grant{}, err
	}
	return grants[0], nil
}

func (e roomEntry) Leave(ctx context.Context, user Identity, room, participant string) error {
	character, err := e.load(ctx, user.ID, participant)
	if err != nil {
		return err
	}
	view, err := e.rooms.Get(room)
	if err != nil {
		return err
	}
	if leave := e.rooms.modes[view.Mode].OnVoluntaryLeave; leave != nil {
		return leave(ctx, room, user, character.ID)
	}
	return e.rooms.Leave(ctx, room, character.ID)
}

func (e roomEntry) JoinExisting(ctx context.Context, user Identity, participant string, filter roomdirectory.JoinRoomFilter) (admission.Grant, error) {
	if err := e.rooms.requireDirectPlayerEntry(filter.Mode); err != nil {
		return admission.Grant{}, err
	}
	character, err := e.character(ctx, user, participant)
	if err != nil {
		return admission.Grant{}, err
	}
	return e.rooms.JoinExisting(ctx, character, filter)
}

func (e roomEntry) JoinOrCreate(ctx context.Context, user Identity, participant string, filter roomdirectory.JoinRoomFilter, name string) (admission.Grant, error) {
	if err := e.rooms.requireDirectPlayerEntry(filter.Mode); err != nil {
		return admission.Grant{}, err
	}
	character, err := e.character(ctx, user, participant)
	if err != nil {
		return admission.Grant{}, err
	}
	return e.rooms.JoinOrCreate(ctx, character, filter, name)
}
