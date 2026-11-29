package backend

import (
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func (r *Rooms) recoveryGeneration(view roomdirectory.RoomView) string {
	if r.directory == nil || !r.directory.recoveryEnabled(view) {
		return ""
	}
	return r.directory.incarnation
}

func (a *API) locateRoomSeat(w http.ResponseWriter, request *http.Request, user Identity) error {
	room, character := request.PathValue("room"), request.PathValue("character")
	if request.URL.RawQuery != "" || !ValidKey(room, 64) || !ValidKey(character, 64) {
		return ErrInvalid
	}
	w.Header().Set("Cache-Control", "no-store")
	location, err := admission.NewSeats(a.store.db).Locate(request.Context(), room, character, user.ID, user.SessionID, checkpointLeaseLagSeconds)
	return Respond(w, location, seatError(err))
}
