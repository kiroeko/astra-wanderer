package directory

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"maps"
	"strings"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

type RoomSearchPage struct {
	Rooms []RoomView `json:"rooms"`
	Next  string     `json:"next,omitempty"`
}

type roomSearchAnchor struct {
	Name string
	ID   string
}

type SearchPageSelection struct {
	viewer string
	query  SearchQuery
	scope  string
	after  roomSearchAnchor
}

func PrepareSearchPage(viewer string, query SearchQuery, cursor string) (SearchPageSelection, error) {
	if query.Offset != 0 || query.Limit < 1 || query.Limit > 256 || query.Sort != "" && query.Sort != "name" {
		return SearchPageSelection{}, ErrInvalid
	}
	if len(query.Labels) == 0 {
		query.Labels = nil
	} else {
		query.Labels = maps.Clone(query.Labels)
	}
	scope, _ := json.Marshal(struct {
		Viewer, Mode, Sort string
		Labels             map[string]string
		MinSeats           int
	}{viewer, query.Mode, query.Sort, query.Labels, query.MinSeats})
	selection := SearchPageSelection{viewer: viewer, query: query, scope: "player-rooms:" + string(scope)}
	if cursor == "" {
		return selection, nil
	}
	const maxRoomNameBytes = 32 * utf8.UTFMax
	const maxRoomNameAnchor = (maxRoomNameBytes*4 + 2) / 3
	maximum := 64
	if query.Sort == "name" {
		maximum += 1 + maxRoomNameAnchor
	}
	anchor, ok := keys.DecodeCursor(selection.scope, cursor, maximum)
	if !ok {
		return SearchPageSelection{}, ErrInvalid
	}
	if query.Sort == "" {
		selection.after.ID = anchor
		return selection, nil
	}
	separator := strings.LastIndexByte(anchor, '.')
	if separator < 0 || !keys.Valid(anchor[:separator], 64) {
		return SearchPageSelection{}, ErrInvalid
	}
	name, err := base64.RawURLEncoding.Strict().DecodeString(anchor[separator+1:])
	if err != nil || !keys.ValidDisplayName(string(name)) {
		return SearchPageSelection{}, ErrInvalid
	}
	selection.after = roomSearchAnchor{Name: string(name), ID: anchor[:separator]}
	return selection, nil
}

// StartsAfter applies the same ordering as the PostgreSQL page to a local room.
func (s SearchPageSelection) StartsAfter(room RoomView) bool {
	if s.query.Sort == "name" && s.after.ID != "" {
		if order := cmp.Compare(room.Name, s.after.Name); order != 0 {
			return order > 0
		}
	}
	return room.ID > s.after.ID
}

func (s SearchPageSelection) Page(rooms []RoomView) RoomSearchPage {
	if rooms == nil {
		rooms = []RoomView{}
	}
	if len(rooms) <= s.query.Limit {
		return RoomSearchPage{Rooms: rooms}
	}
	last := rooms[s.query.Limit-1]
	anchor := last.ID
	if s.query.Sort == "name" {
		anchor += "." + base64.RawURLEncoding.EncodeToString([]byte(last.Name))
	}
	return RoomSearchPage{Rooms: rooms[:s.query.Limit], Next: keys.EncodeCursor(s.scope, anchor)}
}

func (r Repository) SearchPage(ctx context.Context, selection SearchPageSelection) (RoomSearchPage, error) {
	query := selection.query
	query.Limit++
	rooms, err := r.search(ctx, selection.viewer, query, selection.after)
	if err != nil {
		return RoomSearchPage{}, err
	}
	return selection.Page(rooms), nil
}
