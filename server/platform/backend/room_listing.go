package backend

import (
	"context"
	"net/http"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

// UpdateListing changes discovery settings through the room's control guard.
func (r *Rooms) UpdateListing(ctx context.Context, roomID, requester string, manage bool, update roomdirectory.RoomListingUpdate) (roomdirectory.RoomView, error) {
	release, err := r.lockRoomControl(ctx, roomID)
	if err != nil {
		return roomdirectory.RoomView{}, err
	}
	defer release()
	item, err := r.prepareRoomControl(roomID, requester, manage, roomControlInput{listing: &update})
	if err != nil {
		return roomdirectory.RoomView{}, err
	}
	if err := r.checkPendingRoomControl(ctx, roomID); err != nil {
		return roomdirectory.RoomView{}, err
	}
	definition := update.Apply(item.definition)
	if d := r.directory; d != nil {
		definition, err = d.projection().UpdateListing(ctx, d.node.ID, d.incarnation, roomID, update)
		if err != nil {
			return roomdirectory.RoomView{}, err
		}
	}
	r.installRoomListing(roomID, item, definition)
	return r.Get(roomID)
}

func (a *API) registerRoomListingRoutes() {
	a.Protect("PATCH /v1/rooms/{room}/listing", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		id := r.PathValue("room")
		if forwarded, err := a.RouteRoom(w, r, id); forwarded || err != nil {
			return err
		}
		var input roomdirectory.RoomListingUpdate
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		room, err := a.rooms.UpdateListing(r.Context(), id, user.ID, false, input)
		return Respond(w, room, err)
	})
	a.Protect("PATCH /v1/rooms/{room}/admission", a.playerRoomAdmission)
	for _, kind := range []string{"listing", "admission"} {
		a.operator("PATCH /v1/admin/rooms/{room}/"+kind, "rooms."+kind,
			func(w http.ResponseWriter, r *http.Request, actor Identity) error {
				return a.handleRoomControl(w, r, actor, kind)
			})
	}
	a.operator("PATCH /v1/admin/rooms/{room}/policy", "rooms.admission",
		func(w http.ResponseWriter, r *http.Request, actor Identity) error {
			if err := a.authorizeOperator(r.Context(), actor, "rooms.listing"); err != nil {
				return err
			}
			return a.handleRoomControl(w, r, actor, roomControlPolicy)
		})
	a.operator("GET /v1/admin/rooms/{room}/control-operations/{key}", "rooms.read", a.operatorRoomControlStatus)
	a.registerRoomControlRecovery()
}
