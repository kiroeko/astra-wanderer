package backend

import (
	"context"
	"maps"
	"slices"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

// GetClusterRoom reads one room summary, including an unlisted or child room,
// from the current authority directory. It returns ErrNotFound when absent or
// its host lease has expired.
func (r *Rooms) GetClusterRoom(ctx context.Context, id string) (roomdirectory.RoomDirectoryEntry, error) {
	if !ValidKey(id, 64) {
		return roomdirectory.RoomDirectoryEntry{}, ErrInvalid
	}
	page, err := r.SearchClusterRooms(ctx, roomdirectory.RoomDirectoryQuery{ID: id, Limit: 1})
	if err != nil {
		return roomdirectory.RoomDirectoryEntry{}, err
	}
	if len(page.Rooms) == 0 {
		return roomdirectory.RoomDirectoryEntry{}, ErrNotFound
	}
	return page.Rooms[0], nil
}

// SearchClusterRooms searches current authority snapshots, including rooms on
// other hosts with valid leases. Standalone mode searches its local rooms. The
// filter is not a player visibility check and is for trusted server code only.
func (r *Rooms) SearchClusterRooms(ctx context.Context, query roomdirectory.RoomDirectoryQuery) (roomdirectory.RoomDirectoryPage, error) {
	if err := ctx.Err(); err != nil {
		return roomdirectory.RoomDirectoryPage{}, err
	}
	selection, err := roomdirectory.Prepare(query)
	if err != nil {
		return roomdirectory.RoomDirectoryPage{}, directoryError(err)
	}
	if r.directory != nil {
		return r.directory.projection().Query(ctx, selection)
	}
	page := selection.Page()
	matches := selection.LocalMatcher()
	r.mu.RLock()
	defer r.mu.RUnlock()
	if query.ID != "" {
		if item, found := r.items[query.ID]; found && !item.room.Closed() {
			if view := r.view(item); matches(view) {
				selection.Append(&page, view, true, r.draining)
			}
		}
		return page, nil
	}
	for _, id := range slices.Sorted(maps.Keys(r.items)) {
		item := r.items[id]
		if item.room.Closed() {
			continue
		}
		view := r.view(item)
		if matches(view) && !selection.Append(&page, view, true, r.draining) {
			break
		}
	}
	return page, nil
}
