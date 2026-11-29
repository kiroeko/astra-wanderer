package backend

import (
	"context"
	"net/http"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

const maxRoomLookupIDs = 256

func (a *API) lookupRooms(w http.ResponseWriter, r *http.Request, user Identity) error {
	var input RoomLookupHookInput
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	rooms, err := runGameREST(a, r, user, "rooms.lookup", input,
		func(ctx context.Context, projected RoomLookupHookInput) ([]roomdirectory.RoomView, error) {
			if len(projected.IDs) < 1 || len(projected.IDs) > maxRoomLookupIDs {
				return nil, ErrInvalid
			}
			seen := make(map[string]struct{}, len(projected.IDs))
			ids := projected.IDs[:0]
			for _, id := range projected.IDs {
				if !ValidKey(id, 64) {
					return nil, ErrInvalid
				}
				if _, exists := seen[id]; !exists {
					seen[id] = struct{}{}
					ids = append(ids, id)
				}
			}
			return a.rooms.lookupBatch(ctx, user.ID, ids)
		})
	return Respond(w, rooms, err)
}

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
