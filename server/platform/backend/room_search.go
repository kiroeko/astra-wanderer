package backend

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func validLabelKeys(keys []string) bool {
	if len(keys) > roomdirectory.MaxRoomLabels {
		return false
	}
	used := make(map[string]bool, len(keys))
	for _, key := range keys {
		if !roomdirectory.ValidLabelKey(key) || used[key] {
			return false
		}
		used[key] = true
	}
	return true
}

func (m Mode) validLabels(labels map[string]string) bool {
	if len(labels) > len(m.Labels) {
		return false
	}
	for key, value := range labels {
		if !slices.Contains(m.Labels, key) || !ValidKey(value, 48) {
			return false
		}
	}
	return true
}

func readRoomQuery(values url.Values) (roomdirectory.SearchQuery, error) {
	query := roomdirectory.SearchQuery{Mode: values.Get("mode"), Sort: values.Get("sort"), Limit: 256, Labels: make(map[string]string)}
	if query.Mode != "" && !ValidKey(query.Mode, 64) {
		return roomdirectory.SearchQuery{}, ErrInvalid
	}
	switch query.Sort {
	case "", "name", "fullest", "emptiest":
	case "id":
		query.Sort = ""
	default:
		return roomdirectory.SearchQuery{}, ErrInvalid
	}
	for key, input := range values {
		if label, ok := strings.CutPrefix(key, "label."); ok {
			if len(input) != 1 || !roomdirectory.ValidLabelKey(label) || !ValidKey(input[0], 48) || len(query.Labels) >= roomdirectory.MaxRoomLabels {
				return roomdirectory.SearchQuery{}, ErrInvalid
			}
			query.Labels[label] = input[0]
		}
	}
	for _, bound := range []struct {
		key      string
		value    *int
		min, max int
	}{{"limit", &query.Limit, 1, 256}, {"offset", &query.Offset, 0, 100_000}, {"min_seats", &query.MinSeats, 0, 64}} {
		if raw, exists := values[bound.key]; exists {
			if len(raw) != 1 {
				return roomdirectory.SearchQuery{}, ErrInvalid
			}
			value, err := strconv.Atoi(raw[0])
			if err != nil || value < bound.min || value > bound.max {
				return roomdirectory.SearchQuery{}, ErrInvalid
			}
			*bound.value = value
		}
	}
	if raw, exists := values["public_only"]; exists {
		if len(raw) != 1 || raw[0] != "true" && raw[0] != "false" {
			return roomdirectory.SearchQuery{}, ErrInvalid
		}
		query.PublicOnly = raw[0] == "true"
	}
	return query, nil
}

func occupiedSeats(room roomdirectory.RoomView) int {
	return room.Connected + room.Reserved + room.Reconnecting
}

func (r *Rooms) search(ctx context.Context, viewer string, query roomdirectory.SearchQuery) ([]roomdirectory.RoomView, error) {
	if query.PublicOnly {
		viewer = ""
	}
	if !query.PublicOnly && len(query.Labels) == 0 && query.Sort == "" && query.MinSeats == 0 && query.Offset == 0 && query.Limit == 256 {
		return r.browse(ctx, viewer, query.Mode)
	}
	if r.directory != nil {
		return r.directory.projection().Search(ctx, viewer, query)
	}
	rooms := r.searchLocalRooms(viewer, query)
	start := min(query.Offset, len(rooms))
	return rooms[start:min(start+query.Limit, len(rooms))], nil
}

func (r *Rooms) searchLocalRooms(viewer string, query roomdirectory.SearchQuery) []roomdirectory.RoomView {
	rooms := r.List(viewer, query.Mode, false)
	rooms = slices.DeleteFunc(rooms, func(room roomdirectory.RoomView) bool {
		return !roomdirectory.MatchesLabels(room.Labels, query.Labels) ||
			query.MinSeats > 0 && (!room.Accepting || room.Capacity-occupiedSeats(room) < query.MinSeats)
	})
	slices.SortFunc(rooms, func(a, b roomdirectory.RoomView) int {
		var order int
		switch query.Sort {
		case "name":
			order = cmp.Compare(a.Name, b.Name)
		case "fullest":
			order = cmp.Compare(occupiedSeats(b), occupiedSeats(a))
		case "emptiest":
			order = cmp.Compare(occupiedSeats(a), occupiedSeats(b))
		}
		if order == 0 {
			order = cmp.Compare(a.ID, b.ID)
		}
		return order
	})
	return rooms
}

func (r *Rooms) searchRoomPage(ctx context.Context, viewer string, query roomdirectory.SearchQuery, after string) (roomdirectory.RoomSearchPage, error) {
	selection, err := roomdirectory.PrepareSearchPage(viewer, query, after)
	if err != nil {
		return roomdirectory.RoomSearchPage{}, directoryError(err)
	}
	if r.directory != nil {
		return r.directory.projection().SearchPage(ctx, selection)
	}
	rooms := r.searchLocalRooms(viewer, query)
	start := sort.Search(len(rooms), func(index int) bool { return selection.StartsAfter(rooms[index]) })
	return selection.Page(rooms[start:]), nil
}

func (a *API) listRoomPage(w http.ResponseWriter, r *http.Request, user Identity) error {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return ErrInvalid
	}
	for key, value := range values {
		if len(value) != 1 || key != "mode" && key != "sort" && key != "limit" && key != "min_seats" &&
			key != "after" && !strings.HasPrefix(key, "label.") {
			return ErrInvalid
		}
	}
	query, err := readRoomQuery(values)
	if err != nil {
		return err
	}
	input := RoomPageHookInput{Mode: query.Mode, Sort: query.Sort, Labels: query.Labels, Limit: query.Limit, MinSeats: query.MinSeats, After: values.Get("after")}
	page, err := runGameREST(a, r, user, "rooms.list_page", input, func(ctx context.Context, projected RoomPageHookInput) (roomdirectory.RoomSearchPage, error) {
		query, err := projected.query()
		if err != nil {
			return roomdirectory.RoomSearchPage{}, err
		}
		return a.rooms.searchRoomPage(ctx, user.ID, query, projected.After)
	})
	return Respond(w, page, err)
}
