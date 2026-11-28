package backend

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/netcode"
)

const maxOperatorConnectedSeats = 64

type operatorRoomFilter struct {
	ID, Node, Mode, Name, Visibility string
	MinConnected, MaxConnected       int
	Labels                           map[string]string
}

type operatorRoomNode struct {
	ID   string   `json:"id"`
	Role NodeRole `json:"role"`
}

type operatorRoomSummary struct {
	ID string `json:"id"`
	CreateRoom
	Parent       string           `json:"parent_room_id,omitempty"`
	Node         operatorRoomNode `json:"node"`
	Capacity     int              `json:"capacity"`
	Connected    int              `json:"connected"`
	Reserved     int              `json:"reserved"`
	Reconnecting int              `json:"reconnecting"`
	Accepting    bool             `json:"accepting"`
	Draining     bool             `json:"draining"`
	Listed       bool             `json:"listed"`
}

type operatorRoomPage struct {
	Rooms []operatorRoomSummary `json:"rooms"`
	Next  string                `json:"next,omitempty"`
}

func (a *API) registerOperatorRoomDirectory() {
	a.operator("GET /v1/admin/rooms", "rooms.read", a.operatorRoomList)
	a.operator("GET /v1/admin/rooms/{room}", "rooms.read", a.operatorRoomDetail)
}

func operatorRoomListQuery(r *http.Request) (operatorRoomFilter, string, int, error) {
	keys := []string{"id", "node", "mode", "name", "visibility", "min_connected", "max_connected"}
	labels := make(map[string]string)
	for key, values := range r.URL.Query() {
		if label, ok := strings.CutPrefix(key, "label."); ok {
			if !validLabelKey(label) || len(labels) == maxRoomLabels || len(values) != 1 || !ValidKey(values[0], 48) {
				return operatorRoomFilter{}, "", 0, ErrInvalid
			}
			keys = append(keys, key)
			labels[label] = values[0]
		}
	}
	query, limit, err := keysetPageQuery(r, keys...)
	if err != nil {
		return operatorRoomFilter{}, "", 0, err
	}
	filter := operatorRoomFilter{
		ID: query.Get("id"), Node: query.Get("node"), Mode: query.Get("mode"),
		Name: strings.TrimSpace(query.Get("name")), Visibility: query.Get("visibility"),
		MaxConnected: maxOperatorConnectedSeats, Labels: labels,
	}
	for _, key := range []string{filter.ID, filter.Node, filter.Mode} {
		if key != "" && !ValidKey(key, 64) {
			return operatorRoomFilter{}, "", 0, ErrInvalid
		}
	}
	if filter.Name != "" && !validName(filter.Name) {
		return operatorRoomFilter{}, "", 0, ErrInvalid
	}
	switch filter.Visibility {
	case "", "all":
		filter.Visibility = "all"
	case "public", "unlisted", "child":
	default:
		return operatorRoomFilter{}, "", 0, ErrInvalid
	}
	for key, bound := range map[string]*int{"min_connected": &filter.MinConnected, "max_connected": &filter.MaxConnected} {
		if !query.Has(key) {
			continue
		}
		raw := query.Get(key)
		value, err := strconv.Atoi(raw)
		if err != nil || value < 0 || value > maxOperatorConnectedSeats || strconv.Itoa(value) != raw {
			return operatorRoomFilter{}, "", 0, ErrInvalid
		}
		*bound = value
	}
	if filter.MinConnected > filter.MaxConnected {
		return operatorRoomFilter{}, "", 0, ErrInvalid
	}
	return filter, query.Get("after"), limit, nil
}

func (filter operatorRoomFilter) cursorScope() string {
	key, _ := json.Marshal(filter)
	return "operator-rooms:" + string(key)
}

func (filter operatorRoomFilter) matches(view RoomView) bool {
	if filter.ID != "" && view.ID != filter.ID || filter.Node != "" && view.Node.ID != filter.Node ||
		filter.Mode != "" && view.Mode != filter.Mode || filter.Name != "" && !strings.Contains(strings.ToLower(view.Name), strings.ToLower(filter.Name)) ||
		view.Connected < filter.MinConnected || view.Connected > filter.MaxConnected || !matchesLabels(view.Labels, filter.Labels) {
		return false
	}
	switch filter.Visibility {
	case "public":
		return view.ParentRoom == "" && !view.Unlisted
	case "unlisted":
		return view.ParentRoom == "" && view.Unlisted
	case "child":
		return view.ParentRoom != ""
	}
	return true
}

func summarizeOperatorRoom(view RoomView, projected, draining bool) operatorRoomSummary {
	return operatorRoomSummary{ID: view.ID, CreateRoom: view.CreateRoom, Parent: view.ParentRoom,
		Node: operatorRoomNode{ID: view.Node.ID, Role: view.Node.Role}, Capacity: view.Capacity, Connected: view.Connected,
		Reserved: view.Reserved, Reconnecting: view.Reconnecting, Accepting: view.Accepting && !draining, Draining: draining,
		Listed: projected && view.ParentRoom == "" && !view.Unlisted}
}

func (a *API) operatorRoomList(w http.ResponseWriter, r *http.Request, _ Identity) error {
	filter, cursor, limit, err := operatorRoomListQuery(r)
	if err != nil {
		return err
	}
	after, err := parseKeysetCursor(filter.cursorScope(), cursor)
	if err != nil {
		return err
	}
	page, err := a.rooms.operatorRoomPage(r.Context(), filter, after, limit)
	return Respond(w, page, err)
}

func (r *Rooms) operatorRoomPage(ctx context.Context, filter operatorRoomFilter, after string, limit int) (operatorRoomPage, error) {
	page := operatorRoomPage{Rooms: make([]operatorRoomSummary, 0, limit)}
	if r.directory == nil {
		r.mu.RLock()
		defer r.mu.RUnlock()
		for _, id := range slices.Sorted(maps.Keys(r.items)) {
			item := r.items[id]
			if id <= after || item.room.Closed() {
				continue
			}
			view := r.view(item)
			if filter.matches(view) && !page.append(filter, limit, view, true, r.draining) {
				break
			}
		}
		return page, nil
	}
	statement, args := operatorRoomListStatement(filter, after, limit)
	rows, err := r.directory.store.db.QueryContext(ctx, statement, args...)
	if err != nil {
		return operatorRoomPage{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		var projected, hostAccepting bool
		if err := rows.Scan(&raw, &projected, &hostAccepting); err != nil {
			return operatorRoomPage{}, err
		}
		var view RoomView
		if err := json.Unmarshal(raw, &view); err != nil {
			return operatorRoomPage{}, err
		}
		if !page.append(filter, limit, view, projected, !hostAccepting) {
			break
		}
	}
	return page, rows.Err()
}

func (p *operatorRoomPage) append(filter operatorRoomFilter, limit int, view RoomView, projected, draining bool) bool {
	if len(p.Rooms) == limit {
		p.Next = keysetCursor(filter.cursorScope(), p.Rooms[limit-1].ID)
		return false
	}
	p.Rooms = append(p.Rooms, summarizeOperatorRoom(view, projected, draining))
	return true
}

func operatorRoomListStatement(filter operatorRoomFilter, after string, limit int) (string, []any) {
	statement := `SELECT r.snapshot, EXISTS (SELECT 1 FROM room_listings l WHERE l.room_id = r.id), h.accepts_rooms` +
		liveRoom + ` AND h.role <> 'matchmaker' AND r.id > $1`
	args := []any{after}
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	switch filter.Visibility {
	case "public":
		statement += ` AND r.parent_room_id IS NULL AND NOT r.unlisted`
	case "unlisted":
		statement += ` AND r.parent_room_id IS NULL AND r.unlisted`
	case "child":
		statement += ` AND r.parent_room_id IS NOT NULL`
	}
	for _, field := range []struct{ column, value string }{{"r.id", filter.ID}, {"r.host_id", filter.Node}, {"r.mode_key", filter.Mode}} {
		if field.value != "" {
			statement += " AND " + field.column + " = " + bind(field.value)
		}
	}
	if filter.Name != "" {
		statement += ` AND strpos(lower((r.snapshot->>'name') COLLATE "und-x-icu"), lower(` + bind(filter.Name) + ` COLLATE "und-x-icu")) > 0`
	}
	if filter.MinConnected != 0 {
		statement += ` AND (r.snapshot->>'connected')::integer >= ` + bind(filter.MinConnected)
	}
	if filter.MaxConnected != maxOperatorConnectedSeats {
		statement += ` AND (r.snapshot->>'connected')::integer <= ` + bind(filter.MaxConnected)
	}
	statement += roomLabelConditions(filter.Labels, bind)
	return statement + ` ORDER BY r.id LIMIT ` + bind(limit+1), args
}

type operatorRoomDetails struct {
	ManagedRoom
	Draining bool `json:"draining"`
}

func (a *API) operatorRoomDetail(w http.ResponseWriter, r *http.Request, _ Identity) error {
	id := r.PathValue("room")
	if !ValidKey(id, 64) || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	if forwarded, err := a.routeOperatorRoom(w, r, id); forwarded || err != nil {
		return err
	}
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
	r.mu.RUnlock()
	detail := operatorRoomDetails{ManagedRoom: ManagedRoom{RoomView: view, Members: item.room.Members(), Metrics: item.room.Metrics()}, Draining: draining}
	if detail.Members == nil {
		detail.Members = []netcode.RoomMember{}
	}
	if item.room.Closed() {
		return operatorRoomDetails{}, netcode.ErrRoomClosed
	}
	if !r.LeaseActive() {
		return operatorRoomDetails{}, errHostUnavailable
	}
	return detail, nil
}
