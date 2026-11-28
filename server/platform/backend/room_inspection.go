package backend

import (
	"net/http"
	"net/url"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/netcode"
)

type roomInspectionDetails struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Mode         string `json:"mode"`
	Node         Node   `json:"node"`
	Capacity     int    `json:"capacity"`
	Connected    int    `json:"connected"`
	Reconnecting int    `json:"reconnecting"`
	Reserved     int    `json:"reserved"`
	Accepting    bool   `json:"accepting"`
}

type roomInspection struct {
	Room roomInspectionDetails `json:"room"`
	netcode.RoomInspection
	ActionCatalog *netcode.RoomActionCatalog `json:"action_catalog,omitempty"`
}

var errStaleRoomEpoch = &HTTPError{Status: http.StatusConflict, Code: "stale_room_epoch", Message: "room epoch has changed"}

func (a *API) registerRoomInspection() {
	a.operator("GET /v1/admin/rooms/{room}/inspect", "rooms.read", func(w http.ResponseWriter, request *http.Request, user Identity) error {
		id := request.PathValue("room")
		query, err := url.ParseQuery(request.URL.RawQuery)
		state, actions := query.Get("state"), query.Get("actions")
		if err != nil || !ValidKey(id, 64) || len(query["epoch"]) > 1 || len(query["state"]) > 1 || len(query["actions"]) > 1 ||
			query.Has("state") && state != "0" && state != "1" || query.Has("actions") && actions != "0" && actions != "1" {
			return ErrInvalid
		}
		includeState, includeActions := state == "1", actions == "1"
		var expected uint64
		if query.Has("epoch") {
			expected, err = strconv.ParseUint(query.Get("epoch"), 10, 64)
			if err != nil || expected == 0 {
				return ErrInvalid
			}
		}
		if includeState || includeActions {
			if expected == 0 {
				return ErrInvalid
			}
			if err := a.authorizeOperator(request.Context(), user, "rooms.inspect"); err != nil {
				return err
			}
		}
		if directory := a.rooms.directory; directory != nil {
			// Use the current directory on both hops so a local entry left by a
			// lost host lease cannot serve the old room's projection.
			view, err := directory.room(request.Context(), id)
			if err != nil {
				return err
			}
			if view.Node.ID != a.rooms.node.ID {
				return a.forward(w, request, view.Node)
			}
		}
		view, err := a.rooms.inspect(id, expected, includeState, includeActions)
		return Respond(w, view, err)
	})
}

func (r *Rooms) inspect(id string, expected uint64, includeState, includeActions bool) (roomInspection, error) {
	r.mu.RLock()
	item, exists := r.items[id]
	if !exists || item.room.Closed() {
		r.mu.RUnlock()
		return roomInspection{}, ErrNotFound
	}
	if !r.LeaseActive() {
		r.mu.RUnlock()
		return roomInspection{}, errHostUnavailable
	}
	draining := r.draining
	r.mu.RUnlock()
	if expected != 0 && item.room.Epoch() != expected {
		return roomInspection{}, errStaleRoomEpoch
	}
	occupancy := item.room.Occupancy()
	snapshot, err := item.room.Inspect(includeState)
	if err != nil {
		return roomInspection{}, err
	}
	var catalog *netcode.RoomActionCatalog
	if includeActions {
		actions := item.room.ActionCatalog()
		catalog = &actions
	}
	r.mu.RLock()
	current := r.items[id]
	r.mu.RUnlock()
	if current.room != item.room || item.room.Closed() {
		return roomInspection{}, netcode.ErrRoomClosed
	}
	if !r.LeaseActive() {
		return roomInspection{}, errHostUnavailable
	}
	return roomInspection{Room: roomInspectionDetails{ID: id, Name: item.definition.Name, Mode: item.definition.Mode, Node: r.node,
		Capacity: occupancy.Capacity, Connected: occupancy.Connected, Reconnecting: occupancy.Reconnecting,
		Reserved: occupancy.Reserved, Accepting: occupancy.Accepting && !draining}, RoomInspection: snapshot, ActionCatalog: catalog}, nil
}
