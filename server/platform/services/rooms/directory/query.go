package directory

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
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

// Selection is a validated search, with a cursor scoped to exactly its filters.
type Selection struct {
	filter roomDirectoryFilter
	after  string
	limit  int
}

func Prepare(query RoomDirectoryQuery) (Selection, error) {
	filter, err := query.filter()
	if err != nil {
		return Selection{}, err
	}
	limit := query.Limit
	if limit == 0 {
		limit = 32
	}
	if limit < 1 || limit > 100 {
		return Selection{}, ErrInvalid
	}
	after, ok := keys.DecodeCursor(filter.cursorScope(), query.After, 64)
	if !ok {
		return Selection{}, ErrInvalid
	}
	return Selection{filter: filter, after: after, limit: limit}, nil
}

func (s Selection) Cursor(id string) string {
	return keys.EncodeCursor(s.filter.cursorScope(), id)
}

func (s Selection) Page() RoomDirectoryPage {
	return RoomDirectoryPage{Rooms: make([]RoomDirectoryEntry, 0, s.limit)}
}

func (s Selection) LocalMatcher() func(RoomView) bool {
	matchesName := s.filter.nameMatcher()
	return func(view RoomView) bool {
		return view.ID > s.after && s.filter.matches(view, matchesName)
	}
}

// Append returns false if the page is full and a next cursor was set.
func (s Selection) Append(page *RoomDirectoryPage, view RoomView, projected, draining bool) bool {
	if len(page.Rooms) == s.limit {
		page.Next = s.Cursor(page.Rooms[s.limit-1].ID)
		return false
	}
	page.Rooms = append(page.Rooms, summarizeDirectoryRoom(view, projected, draining))
	return true
}

func (query RoomDirectoryQuery) filter() (roomDirectoryFilter, error) {
	filter := roomDirectoryFilter{
		ID: query.ID, Node: query.Node, Mode: query.Mode, Name: strings.TrimSpace(query.Name),
		Visibility: query.Visibility, MaxConnected: maxDirectoryConnectedSeats, Labels: query.Labels,
	}
	for _, key := range []string{filter.ID, filter.Node, filter.Mode} {
		if key != "" && !keys.Valid(key, 64) {
			return roomDirectoryFilter{}, ErrInvalid
		}
	}
	if filter.Name != "" && !keys.ValidDisplayName(filter.Name) {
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
	if len(filter.Labels) > MaxRoomLabels {
		return roomDirectoryFilter{}, ErrInvalid
	}
	for key, value := range filter.Labels {
		if !ValidLabelKey(key) || !keys.Valid(value, 48) {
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
		view.Connected < filter.MinConnected || view.Connected > filter.MaxConnected || !MatchesLabels(view.Labels, filter.Labels) {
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

func (r Repository) Query(ctx context.Context, s Selection) (RoomDirectoryPage, error) {
	page := s.Page()
	statement, args := s.Statement()
	rows, err := r.db.QueryContext(ctx, statement, args...)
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
		if !s.Append(&page, view, projected, !hostAccepting) {
			break
		}
	}
	return page, rows.Err()
}

func (s Selection) Statement() (string, []any) {
	filter := s.filter
	statement := `SELECT r.snapshot, EXISTS (SELECT 1 FROM room_listings l WHERE l.room_id = r.id), h.accepts_rooms` +
		liveRoom + ` AND h.role <> 'matchmaker' AND r.id > $1`
	args := []any{s.after}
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
	return statement + ` ORDER BY r.id LIMIT ` + bind(s.limit+1), args
}
