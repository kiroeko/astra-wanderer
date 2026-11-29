package backend

import (
	"context"
	"net/http"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

// UpdateListing changes the discovery settings of a locally hosted room.
// The caller supplies manage only after checking operator privileges.
func (r *Rooms) UpdateListing(ctx context.Context, roomID, requester string, manage bool, update roomdirectory.RoomListingUpdate) (roomdirectory.RoomView, error) {
	if update.Labels == nil && update.Unlisted == nil {
		return roomdirectory.RoomView{}, ErrInvalid
	}
	// Filtered admission reads the listing under the same guard as seat changes.
	r.admitMu.Lock()
	defer r.admitMu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	item, err := r.editableRoomLocked(roomID, requester, manage)
	if err != nil {
		return roomdirectory.RoomView{}, err
	}
	if update.Unlisted != nil && !*update.Unlisted && item.parentRoom != "" {
		return roomdirectory.RoomView{}, ErrForbidden
	}
	if !r.modes[item.definition.Mode].validLabels(update.Labels) {
		return roomdirectory.RoomView{}, ErrInvalid
	}
	if r.directory == nil {
		item.definition = update.Apply(item.definition)
	} else {
		definition, err := r.directory.projection().UpdateListing(ctx, r.directory.node.ID, r.directory.incarnation, roomID, update)
		if err != nil {
			return roomdirectory.RoomView{}, err
		}
		item.definition = definition
	}
	r.items[roomID] = item
	return r.view(item), nil
}

func (a *API) registerRoomListingRoutes() {
	handler := func(manage bool) accountEndpoint {
		return func(w http.ResponseWriter, r *http.Request, user Identity) error {
			id := r.PathValue("room")
			if forwarded, err := a.RouteRoom(w, r, id); forwarded || err != nil {
				return err
			}
			var input roomdirectory.RoomListingUpdate
			if err := ReadJSON(w, r, &input); err != nil {
				return err
			}
			if !manage {
				room, err := a.rooms.UpdateListing(r.Context(), id, user.ID, false, input)
				return Respond(w, room, err)
			}
			var room roomdirectory.RoomView
			err := a.store.audit(r.Context(), user, "room_listing", id, input, func() error {
				var err error
				room, err = a.rooms.UpdateListing(r.Context(), id, user.ID, true, input)
				return err
			})
			return Respond(w, room, err)
		}
	}
	a.Protect("PATCH /v1/rooms/{room}/listing", handler(false))
	a.operator("PATCH /v1/admin/rooms/{room}/listing", "rooms.listing", handler(true))
	a.Protect("PATCH /v1/rooms/{room}/admission", a.admissionHandler(false))
	a.operator("PATCH /v1/admin/rooms/{room}/admission", "rooms.admission", a.admissionHandler(true))
}
