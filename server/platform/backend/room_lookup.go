package backend

import (
	"context"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func (r *Rooms) lookupBatch(ctx context.Context, viewer string, ids []string) ([]roomdirectory.RoomView, error) {
	result := make([]roomdirectory.RoomView, 0, len(ids))
	if r.directory == nil {
		r.mu.RLock()
		defer r.mu.RUnlock()
		for _, id := range ids {
			item, found := r.items[id]
			if !found || item.room.Closed() || item.parentRoom != "" ||
				item.definition.Unlisted && (viewer == "" || item.owner != viewer) {
				continue
			}
			result = append(result, r.view(item))
		}
		return result, nil
	}
	views, err := r.directory.projection().Lookup(ctx, viewer, ids)
	if err != nil {
		return nil, directoryError(err)
	}
	for _, id := range ids {
		view, found := views[id]
		if !found {
			continue
		}
		if view.Node.ID == r.node.ID {
			view, err = r.withLocalOccupancy(view)
			if err != nil {
				continue
			}
		}
		result = append(result, view)
	}
	return result, nil
}
