package backend

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func (a *API) registerOperatorRoomDirectory() {
	a.operator("GET /v1/admin/rooms", "rooms.read", a.operatorRoomList)
	a.operator("GET /v1/admin/rooms/{room}", "rooms.read", a.operatorRoomDetail)
}

func operatorRoomListQuery(r *http.Request) (roomdirectory.RoomDirectoryQuery, error) {
	keys := []string{"id", "node", "mode", "name", "visibility", "min_connected", "max_connected"}
	labels := make(map[string]string)
	for key, values := range r.URL.Query() {
		if label, ok := strings.CutPrefix(key, "label."); ok {
			if !roomdirectory.ValidLabelKey(label) || len(labels) == roomdirectory.MaxRoomLabels || len(values) != 1 {
				return roomdirectory.RoomDirectoryQuery{}, ErrInvalid
			}
			keys = append(keys, key)
			labels[label] = values[0]
		}
	}
	query, limit, err := keysetPageQuery(r, keys...)
	if err != nil {
		return roomdirectory.RoomDirectoryQuery{}, err
	}
	filter := roomdirectory.RoomDirectoryQuery{
		ID: query.Get("id"), Node: query.Get("node"), Mode: query.Get("mode"),
		Name: query.Get("name"), Visibility: roomdirectory.RoomDirectoryVisibility(query.Get("visibility")),
		Labels: labels, After: query.Get("after"), Limit: limit,
	}
	for key, bound := range map[string]**int{"min_connected": &filter.MinConnected, "max_connected": &filter.MaxConnected} {
		if !query.Has(key) {
			continue
		}
		raw := query.Get(key)
		value, err := strconv.Atoi(raw)
		if err != nil || strconv.Itoa(value) != raw {
			return roomdirectory.RoomDirectoryQuery{}, ErrInvalid
		}
		*bound = &value
	}
	return filter, nil
}

func (a *API) operatorRoomList(w http.ResponseWriter, r *http.Request, _ Identity) error {
	query, err := operatorRoomListQuery(r)
	if err != nil {
		return err
	}
	page, err := a.rooms.SearchClusterRooms(r.Context(), query)
	return Respond(w, page, err)
}

type operatorRoomDetails struct {
	ManagedRoom
	Draining    bool `json:"draining"`
	MaxCapacity int  `json:"max_capacity"`
}

func (a *API) operatorRoomDetail(w http.ResponseWriter, r *http.Request, _ Identity) error {
	id := r.PathValue("room")
	if !ValidKey(id, 64) || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	if forwarded, err := a.routeOperatorRoom(w, r, id); forwarded || err != nil {
		return err
	}
	release, err := a.rooms.lockRoomControl(r.Context(), id)
	if err != nil {
		return err
	}
	defer release()
	detail, err := a.rooms.operatorRoomDetails(id)
	return Respond(w, detail, err)
}

// Resolve the authority on each hop. A stale local room must never bypass
// the directory lease check.
func (a *API) routeOperatorRoom(w http.ResponseWriter, r *http.Request, id string) (bool, error) {
	directory := a.rooms.directory
	if directory == nil {
		return false, nil
	}
	view, err := directory.room(r.Context(), id)
	if err != nil || a.rooms.node.ID == view.Node.ID {
		return false, err
	}
	return true, a.forward(w, r, view.Node)
}

func (r *Rooms) operatorRoomDetails(id string) (operatorRoomDetails, error) {
	r.mu.RLock()
	item, exists := r.items[id]
	if !exists || item.room.Closed() {
		r.mu.RUnlock()
		return operatorRoomDetails{}, ErrNotFound
	}
	view, draining := r.view(item), r.draining
	maxCapacity := r.modes[item.definition.Mode].Options.Config.MaxPlayers
	r.mu.RUnlock()
	detail := operatorRoomDetails{ManagedRoom: ManagedRoom{RoomView: view, Members: item.room.Members(), Metrics: item.room.Metrics()}, Draining: draining, MaxCapacity: maxCapacity}
	if detail.Members == nil {
		detail.Members = []netcode.RoomMember{}
	}
	if item.room.Closed() {
		return operatorRoomDetails{}, netcode.ErrRoomClosed
	}
	if !r.LeaseActive() {
		return operatorRoomDetails{}, roomdirectory.ErrUnavailable
	}
	return detail, nil
}
