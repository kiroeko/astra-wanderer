package backend

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

const maxDirectoryConnectedSeats = 64

// RoomDirectoryVisibility selects authority entries, independently of whether
// the player discovery projection is currently present.
type RoomDirectoryVisibility string

const (
	RoomDirectoryAll      RoomDirectoryVisibility = "all"
	RoomDirectoryPublic   RoomDirectoryVisibility = "public"
	RoomDirectoryUnlisted RoomDirectoryVisibility = "unlisted"
	RoomDirectoryChild    RoomDirectoryVisibility = "child"
)

// RoomDirectoryQuery filters the room projection for trusted Go callers.
// MinConnected and MaxConnected are inclusive bounds on connected seats.
// Unset bounds, visibility and limit default to 0–64, all and 32.
type RoomDirectoryQuery struct {
	ID, Node, Mode, Name       string
	Visibility                 RoomDirectoryVisibility
	MinConnected, MaxConnected *int
	Labels                     map[string]string
	After                      string
	Limit                      int
}

type roomDirectoryFilter struct {
	ID, Node, Mode, Name       string
	Visibility                 RoomDirectoryVisibility
	MinConnected, MaxConnected int
	Labels                     map[string]string
}

// RoomDirectoryNode is the host identity without routing addresses.
type RoomDirectoryNode struct {
	ID   string   `json:"id"`
	Role NodeRole `json:"role"`
}

// RoomDirectoryEntry is an authority summary without members or world state.
type RoomDirectoryEntry struct {
	ID string `json:"id"`
	CreateRoom
	Parent       string            `json:"parent_room_id,omitempty"`
	Node         RoomDirectoryNode `json:"node"`
	Capacity     int               `json:"capacity"`
	Connected    int               `json:"connected"`
	Reserved     int               `json:"reserved"`
	Reconnecting int               `json:"reconnecting"`
	Accepting    bool              `json:"accepting"`
	Draining     bool              `json:"draining"`
	Listed       bool              `json:"listed"`
}

// RoomDirectoryPage is ordered by room ID. Next is scoped to the query filters.
type RoomDirectoryPage struct {
	Rooms []RoomDirectoryEntry `json:"rooms"`
	Next  string               `json:"next,omitempty"`
}

// GetClusterRoom reads one room summary, including an unlisted or child room,
// from the current authority directory. It returns ErrNotFound when absent or
// its host lease has expired.
func (r *Rooms) GetClusterRoom(ctx context.Context, id string) (RoomDirectoryEntry, error) {
	if !ValidKey(id, 64) {
		return RoomDirectoryEntry{}, ErrInvalid
	}
	page, err := r.SearchClusterRooms(ctx, RoomDirectoryQuery{ID: id, Limit: 1})
	if err != nil {
		return RoomDirectoryEntry{}, err
	}
	if len(page.Rooms) == 0 {
		return RoomDirectoryEntry{}, ErrNotFound
	}
	return page.Rooms[0], nil
}

// SearchClusterRooms searches current authority snapshots, including rooms on
// other hosts with valid leases. Standalone mode searches its local rooms. The
// filter is not a player visibility check and is for trusted server code only.
func (r *Rooms) SearchClusterRooms(ctx context.Context, query RoomDirectoryQuery) (RoomDirectoryPage, error) {
	if err := ctx.Err(); err != nil {
		return RoomDirectoryPage{}, err
	}
	filter, err := query.filter()
	if err != nil {
		return RoomDirectoryPage{}, err
	}
	limit := query.Limit
	if limit == 0 {
		limit = 32
	}
	if limit < 1 || limit > 100 {
		return RoomDirectoryPage{}, ErrInvalid
	}
	after, err := parseKeysetCursor(filter.cursorScope(), query.After)
	if err != nil {
		return RoomDirectoryPage{}, err
	}
	return r.roomDirectoryPage(ctx, filter, after, limit)
}

func (query RoomDirectoryQuery) filter() (roomDirectoryFilter, error) {
	filter := roomDirectoryFilter{
		ID: query.ID, Node: query.Node, Mode: query.Mode, Name: strings.TrimSpace(query.Name),
		Visibility: query.Visibility, MaxConnected: maxDirectoryConnectedSeats, Labels: query.Labels,
	}
	for _, key := range []string{filter.ID, filter.Node, filter.Mode} {
		if key != "" && !ValidKey(key, 64) {
			return roomDirectoryFilter{}, ErrInvalid
		}
	}
	if filter.Name != "" && !validName(filter.Name) {
		return roomDirectoryFilter{}, ErrInvalid
	}
	switch filter.Visibility {
	case "", RoomDirectoryAll:
		filter.Visibility = RoomDirectoryAll
	case RoomDirectoryPublic, RoomDirectoryUnlisted, RoomDirectoryChild:
	default:
		return roomDirectoryFilter{}, ErrInvalid
	}
	if query.MinConnected != nil {
		filter.MinConnected = *query.MinConnected
	}
	if query.MaxConnected != nil {
		filter.MaxConnected = *query.MaxConnected
	}
	if filter.MinConnected < 0 || filter.MaxConnected > maxDirectoryConnectedSeats || filter.MinConnected > filter.MaxConnected {
		return roomDirectoryFilter{}, ErrInvalid
	}
	if len(filter.Labels) > maxRoomLabels {
		return roomDirectoryFilter{}, ErrInvalid
	}
	for key, value := range filter.Labels {
		if !validLabelKey(key) || !ValidKey(value, 48) {
			return roomDirectoryFilter{}, ErrInvalid
		}
	}
	// Nil and empty label filters represent the same cursor scope.
	if len(filter.Labels) == 0 {
		filter.Labels = map[string]string{}
	}
	return filter, nil
}

func (filter roomDirectoryFilter) cursorScope() string {
	key, _ := json.Marshal(filter)
	return "operator-rooms:" + string(key)
}

func (filter roomDirectoryFilter) nameMatcher() func(string) bool {
	if filter.Name == "" {
		return nil
	}
	// Match PostgreSQL's contextual root-locale lowercasing.
	lowercase := cases.Lower(language.Und)
	name := lowercase.String(filter.Name)
	return func(candidate string) bool {
		return strings.Contains(lowercase.String(candidate), name)
	}
}

func (filter roomDirectoryFilter) matches(view RoomView, matchesName func(string) bool) bool {
	if filter.ID != "" && view.ID != filter.ID || filter.Node != "" && view.Node.ID != filter.Node ||
		filter.Mode != "" && view.Mode != filter.Mode || matchesName != nil && !matchesName(view.Name) ||
		view.Connected < filter.MinConnected || view.Connected > filter.MaxConnected || !matchesLabels(view.Labels, filter.Labels) {
		return false
	}
	switch filter.Visibility {
	case RoomDirectoryPublic:
		return view.ParentRoom == "" && !view.Unlisted
	case RoomDirectoryUnlisted:
		return view.ParentRoom == "" && view.Unlisted
	case RoomDirectoryChild:
		return view.ParentRoom != ""
	}
	return true
}

func summarizeDirectoryRoom(view RoomView, projected, draining bool) RoomDirectoryEntry {
	return RoomDirectoryEntry{ID: view.ID, CreateRoom: view.CreateRoom, Parent: view.ParentRoom,
		Node: RoomDirectoryNode{ID: view.Node.ID, Role: view.Node.Role}, Capacity: view.Capacity, Connected: view.Connected,
		Reserved: view.Reserved, Reconnecting: view.Reconnecting, Accepting: view.Accepting && !draining, Draining: draining,
		Listed: projected && view.ParentRoom == "" && !view.Unlisted}
}

func (r *Rooms) roomDirectoryPage(ctx context.Context, filter roomDirectoryFilter, after string, limit int) (RoomDirectoryPage, error) {
	page := RoomDirectoryPage{Rooms: make([]RoomDirectoryEntry, 0, limit)}
	if r.directory == nil {
		matchesName := filter.nameMatcher()
		r.mu.RLock()
		defer r.mu.RUnlock()
		if filter.ID != "" {
			item, found := r.items[filter.ID]
			if found && filter.ID > after && !item.room.Closed() {
				if view := r.view(item); filter.matches(view, matchesName) {
					page.append(filter, limit, view, true, r.draining)
				}
			}
			return page, nil
		}
		for _, id := range slices.Sorted(maps.Keys(r.items)) {
			item := r.items[id]
			if id <= after || item.room.Closed() {
				continue
			}
			view := r.view(item)
			if filter.matches(view, matchesName) && !page.append(filter, limit, view, true, r.draining) {
				break
			}
		}
		return page, nil
	}
	statement, args := roomDirectoryStatement(filter, after, limit)
	rows, err := r.directory.store.db.QueryContext(ctx, statement, args...)
	if err != nil {
		return RoomDirectoryPage{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		var projected, hostAccepting bool
		if err := rows.Scan(&raw, &projected, &hostAccepting); err != nil {
			return RoomDirectoryPage{}, err
		}
		var view RoomView
		if err := json.Unmarshal(raw, &view); err != nil {
			return RoomDirectoryPage{}, err
		}
		if !page.append(filter, limit, view, projected, !hostAccepting) {
			break
		}
	}
	return page, rows.Err()
}

func (p *RoomDirectoryPage) append(filter roomDirectoryFilter, limit int, view RoomView, projected, draining bool) bool {
	if len(p.Rooms) == limit {
		p.Next = keysetCursor(filter.cursorScope(), p.Rooms[limit-1].ID)
		return false
	}
	p.Rooms = append(p.Rooms, summarizeDirectoryRoom(view, projected, draining))
	return true
}

func roomDirectoryStatement(filter roomDirectoryFilter, after string, limit int) (string, []any) {
	statement := `SELECT r.snapshot, EXISTS (SELECT 1 FROM room_listings l WHERE l.room_id = r.id), h.accepts_rooms` +
		liveRoom + ` AND h.role <> 'matchmaker' AND r.id > $1`
	args := []any{after}
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	switch filter.Visibility {
	case RoomDirectoryPublic:
		statement += ` AND r.parent_room_id IS NULL AND NOT r.unlisted`
	case RoomDirectoryUnlisted:
		statement += ` AND r.parent_room_id IS NULL AND r.unlisted`
	case RoomDirectoryChild:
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
	if filter.MaxConnected != maxDirectoryConnectedSeats {
		statement += ` AND (r.snapshot->>'connected')::integer <= ` + bind(filter.MaxConnected)
	}
	statement += roomLabelConditions(filter.Labels, bind)
	return statement + ` ORDER BY r.id LIMIT ` + bind(limit+1), args
}
