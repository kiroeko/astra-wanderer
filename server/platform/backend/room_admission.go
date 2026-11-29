package backend

import (
	"context"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

// RoomAdmissionUpdate changes the policy for new seats. Nil fields are omitted.
type RoomAdmissionUpdate struct {
	Capacity           *int  `json:"capacity,omitempty"`
	Accepting          *bool `json:"accepting,omitempty"`
	ReservationSeconds *int  `json:"reservation_seconds,omitempty"`
}

// UpdateAdmission changes a local room's admission policy and publishes its
// latest occupancy. The caller supplies manage only for authorized operations.
func (r *Rooms) UpdateAdmission(ctx context.Context, roomID, requester string, manage bool, input RoomAdmissionUpdate) (roomdirectory.RoomView, error) {
	release, err := r.lockRoomControl(ctx, roomID)
	if err != nil {
		return roomdirectory.RoomView{}, err
	}
	defer release()
	item, err := r.prepareRoomControl(roomID, requester, manage, roomControlInput{admission: &input})
	if err != nil {
		return roomdirectory.RoomView{}, err
	}
	if err := r.checkPendingRoomControl(ctx, roomID); err != nil {
		return roomdirectory.RoomView{}, err
	}
	if err := applyRoomAdmission(ctx, item, input); err != nil {
		return roomdirectory.RoomView{}, err
	}
	// The room already applied the change. Try to publish it even if the
	// request ended after the operation entered the room loop.
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return r.publishControlledOccupancy(work, roomID)
}

func applyRoomAdmission(ctx context.Context, item roomInstance, input RoomAdmissionUpdate) error {
	change := netcode.AdmissionUpdate{Capacity: input.Capacity, Accepting: input.Accepting}
	if input.ReservationSeconds != nil {
		seconds := *input.ReservationSeconds
		if seconds < 1 || seconds > int(netcode.MaxReservationTTL/time.Second) {
			return ErrInvalid
		}
		ttl := time.Duration(seconds) * time.Second
		change.ReservationTTL = &ttl
	}
	return item.room.UpdateAdmission(ctx, change)
}

// The caller holds r.mu while reading and checking the room.
func (r *Rooms) editableRoomLocked(roomID, requester string, manage bool) (roomInstance, error) {
	item, found := r.items[roomID]
	if !found || item.room.Closed() {
		return roomInstance{}, ErrNotFound
	}
	if !manage && requester != item.owner {
		return roomInstance{}, ErrForbidden
	}
	if !r.LeaseActive() {
		return roomInstance{}, roomdirectory.ErrUnavailable
	}
	return item, nil
}

func (a *API) playerRoomAdmission(w http.ResponseWriter, r *http.Request, user Identity) error {
	id := r.PathValue("room")
	if forwarded, err := a.RouteRoom(w, r, id); forwarded || err != nil {
		return err
	}
	var input RoomAdmissionUpdate
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	_, err := a.rooms.UpdateAdmission(r.Context(), id, user.ID, false, input)
	return emptyResponse(w, err)
}
