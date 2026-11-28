package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"net/http"
)

// RoomListingUpdate changes a room's discovery settings. Nil leaves the
// field unchanged. A non-nil Labels map replaces the complete label set.
type RoomListingUpdate struct {
	Labels   map[string]string `json:"labels"`
	Unlisted *bool             `json:"unlisted,omitempty"`
}

func (u RoomListingUpdate) apply(definition CreateRoom) CreateRoom {
	if u.Labels != nil {
		definition.Labels = maps.Clone(u.Labels)
	}
	if u.Unlisted != nil {
		definition.Unlisted = *u.Unlisted
	}
	return definition
}

// UpdateListing changes the discovery settings of a locally hosted room.
// The caller supplies manage only after checking operator privileges.
func (r *Rooms) UpdateListing(ctx context.Context, roomID, requester string, manage bool, update RoomListingUpdate) (RoomView, error) {
	if update.Labels == nil && update.Unlisted == nil {
		return RoomView{}, ErrInvalid
	}
	// Filtered admission reads the listing under the same guard as seat changes.
	r.admitMu.Lock()
	defer r.admitMu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	item, err := r.editableRoomLocked(roomID, requester, manage)
	if err != nil {
		return RoomView{}, err
	}
	if update.Unlisted != nil && !*update.Unlisted && item.parentRoom != "" {
		return RoomView{}, ErrForbidden
	}
	if !r.modes[item.definition.Mode].validLabels(update.Labels) {
		return RoomView{}, ErrInvalid
	}
	if r.directory == nil {
		item.definition = update.apply(item.definition)
	} else {
		definition, err := r.directory.updateListing(ctx, roomID, update)
		if err != nil {
			return RoomView{}, err
		}
		item.definition = definition
	}
	r.items[roomID] = item
	return r.view(item), nil
}

func (d *roomDirectory) updateListing(ctx context.Context, id string, update RoomListingUpdate) (CreateRoom, error) {
	return InTx(ctx, d.store, func(tx *sql.Tx) (CreateRoom, error) {
		// Use the committed listing as the base for a partial update. This
		// also makes a retry safe when a previous commit lost its response.
		current, err := scanRoom(tx.QueryRowContext(ctx, `SELECT r.snapshot`+liveRoom+
			` AND r.id = $1 AND h.id = $2 AND h.incarnation = $3 FOR UPDATE`, id, d.node.ID, d.incarnation))
		if err == ErrNotFound {
			return CreateRoom{}, errHostUnavailable
		}
		if err != nil {
			return CreateRoom{}, err
		}
		next := update.apply(current.CreateRoom)
		if sameRoomRequest(next, current.CreateRoom) {
			return next, nil
		}
		// Replacing the top-level labels object also clears keys omitted
		// by the new declaration.
		labels := next.Labels
		if labels == nil {
			labels = map[string]string{}
		}
		encoded, err := json.Marshal(labels)
		if err != nil {
			return CreateRoom{}, err
		}
		result, err := tx.ExecContext(ctx, `UPDATE hosted_rooms r
			SET unlisted = $1, snapshot = r.snapshot || jsonb_build_object('unlisted', $1::boolean, 'labels', $2::jsonb)
			FROM room_hosts h WHERE h.id = r.host_id AND r.id = $3 AND h.id = $4 AND h.incarnation = $5
			AND h.lease_until > clock_timestamp()`, next.Unlisted, string(encoded), id, d.node.ID, d.incarnation)
		if err != nil {
			return CreateRoom{}, err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return CreateRoom{}, err
		}
		if changed != 1 {
			return CreateRoom{}, errHostUnavailable
		}
		return next, markLive(ctx, tx, roomTopic)
	})
}

func (a *API) registerRoomListingRoutes() {
	handler := func(manage bool) accountEndpoint {
		return func(w http.ResponseWriter, r *http.Request, user Identity) error {
			id := r.PathValue("room")
			if forwarded, err := a.RouteRoom(w, r, id); forwarded || err != nil {
				return err
			}
			var input RoomListingUpdate
			if err := ReadJSON(w, r, &input); err != nil {
				return err
			}
			if !manage {
				room, err := a.rooms.UpdateListing(r.Context(), id, user.ID, false, input)
				return Respond(w, room, err)
			}
			var room RoomView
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
