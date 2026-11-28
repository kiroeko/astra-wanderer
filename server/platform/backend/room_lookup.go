package backend

import (
	"context"
	"net/http"
)

const maxRoomLookupIDs = 256

func (a *API) lookupRooms(w http.ResponseWriter, r *http.Request, user Identity) error {
	var input struct {
		IDs []string `json:"ids"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	if len(input.IDs) < 1 || len(input.IDs) > maxRoomLookupIDs {
		return ErrInvalid
	}
	seen := make(map[string]struct{}, len(input.IDs))
	ids := input.IDs[:0]
	for _, id := range input.IDs {
		if !ValidKey(id, 64) {
			return ErrInvalid
		}
		if _, exists := seen[id]; !exists {
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}
	rooms, err := a.rooms.lookupBatch(r.Context(), user.ID, ids)
	return Respond(w, rooms, err)
}

func (r *Rooms) lookupBatch(ctx context.Context, viewer string, ids []string) ([]RoomView, error) {
	result := make([]RoomView, 0, len(ids))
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
	views, err := r.directory.lookupBatch(ctx, viewer, ids)
	if err != nil {
		return nil, err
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

func (d *roomDirectory) lookupBatch(ctx context.Context, viewer string, ids []string) (map[string]RoomView, error) {
	const query = `SELECT r.snapshot` + discoverableRoom + ` AND r.id = ANY($1::varchar[])
		AND r.parent_room_id IS NULL AND (NOT r.unlisted OR (r.owner_id = $2 AND $2 <> ''))`
	rows, err := d.store.db.QueryContext(ctx, query, ids, viewer)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	views := make(map[string]RoomView, len(ids))
	for rows.Next() {
		view, err := scanRoom(rows)
		if err != nil {
			return nil, err
		}
		views[view.ID] = view
	}
	return views, rows.Err()
}
