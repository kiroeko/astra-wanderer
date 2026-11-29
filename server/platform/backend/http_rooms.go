package backend

import (
	"context"

	roomhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/rooms"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func (a *API) registerRoomRoutes() error {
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
				_, err = a.store.personalWorld(ctx, room.WorldID, viewer)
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
	if err := roomhttp.RegisterCreation(a.Protect, a.rooms.Create); err != nil {
		return err
	}
	entry := roomEntry{rooms: a.rooms, load: a.store.Character}
	if err := roomhttp.RegisterSeats(a.Protect, entry, a.RouteRoom); err != nil {
		return err
	}
	if err := roomhttp.RegisterJoin(a.Protect, entry); err != nil {
		return err
	}
	if err := roomhttp.RegisterClose(a.Protect, func(ctx context.Context, room, owner string) error {
		return a.rooms.Close(ctx, room, owner, false)
	}, a.RouteRoom); err != nil {
		return err
	}
	seats := admission.NewSeats(a.store.db)
	if err := roomhttp.RegisterReconnect(a.Protect, func(ctx context.Context, user Identity, room, participant string) (admission.SeatLocation, error) {
		location, err := seats.Locate(ctx, room, participant, user.ID, user.SessionID, checkpointLeaseLagSeconds)
		return location, seatError(err)
	}); err != nil {
		return err
	}
	a.registerPersonalWorldRoutes()
	return nil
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
	return e.rooms.Leave(ctx, room, character.ID)
}

func (e roomEntry) JoinExisting(ctx context.Context, user Identity, participant string, filter roomdirectory.JoinRoomFilter) (admission.Grant, error) {
	character, err := e.character(ctx, user, participant)
	if err != nil {
		return admission.Grant{}, err
	}
	return e.rooms.JoinExisting(ctx, character, filter)
}

func (e roomEntry) JoinOrCreate(ctx context.Context, user Identity, participant string, filter roomdirectory.JoinRoomFilter, name string) (admission.Grant, error) {
	character, err := e.character(ctx, user, participant)
	if err != nil {
		return admission.Grant{}, err
	}
	return e.rooms.JoinOrCreate(ctx, character, filter, name)
}
