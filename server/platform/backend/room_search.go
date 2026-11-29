package backend

import (
	"cmp"
	"context"
	"slices"
	"sort"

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
