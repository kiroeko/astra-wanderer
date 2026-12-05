package backend

import (
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type roomCreation struct {
	parentWorld            string
	ownerRooms, totalRooms int
	existing               roomdirectory.RoomView
}

// Callers hold createMu while constructing a room. The registry lock only
// protects this snapshot and the link guard used by the closing paths.
func (r *Rooms) inspectRoomCreation(owner string, request *roomdirectory.CreateRoom, requestID, parent string, mode Mode) (roomCreation, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.draining || !r.LeaseActive() {
		return roomCreation{}, netcode.ErrRoomLocked
	}
	creation := roomCreation{totalRooms: len(r.items)}
	var linkedActivity bool
	if parent != "" {
		source, ok := r.items[parent]
		if !ok || source.room.Closed() {
			return roomCreation{}, ErrNotFound
		}
		if source.room.Terminating() {
			return roomCreation{}, netcode.ErrRoomLocked
		}
		linkedActivity = source.definition.Personal && mode.acceptsLinkedActivity() && request.Unlisted && !request.Personal && requestID != ""
		if source.owner != owner || mode.Parent != source.definition.Mode && !linkedActivity {
			return roomCreation{}, ErrForbidden
		}
		if source.definition.Personal && !linkedActivity {
			if !mode.PersonalWorld {
				return roomCreation{}, ErrForbidden
			}
			request.Personal, creation.parentWorld = true, source.worldID
		}
	}
	savedMode := mode.Persistent || request.Personal && parent == ""
	for _, item := range r.items {
		if item.room.Closed() {
			// A standalone close can still be retiring ordered results.
			if r.directory == nil && request.Personal && item.definition.Personal && item.worldID != "" &&
				item.owner == owner && item.parentRoom == parent && item.definition.Mode == mode.Key {
				return roomCreation{}, errPersonalWorldRecovering
			}
			continue
		}
		if parent != "" && item.parentRoom == parent && item.definition.Mode == request.Mode {
			if linkedActivity && item.requestID != requestID {
				return roomCreation{}, ErrConflict
			}
			return roomCreation{existing: r.view(item)}, nil
		}
		if item.owner != owner || item.parentRoom != "" {
			continue
		}
		creation.ownerRooms++
		if requestID != "" && requestID == item.requestID {
			if !roomdirectory.SameRoomRequest(*request, item.createRequest) {
				return roomCreation{}, ErrConflict
			}
			return roomCreation{existing: r.view(item)}, nil
		}
		if savedMode && item.definition.Mode == mode.Key && item.worldID != "" && item.definition.Personal == request.Personal {
			prior, err := reopenWorld(r.view(item), *request)
			return roomCreation{existing: prior}, err
		}
	}
	r.creatingParent, r.creatingOwner = parent, owner
	return creation, nil
}

func (r *Rooms) finishRoomCreation() {
	r.mu.Lock()
	r.creatingParent, r.creatingOwner = "", ""
	r.mu.Unlock()
}

// Check again after slow startup, and after publication before installing the
// ready runtime. Drain can therefore see the room or prevent its installation.
func (r *Rooms) createdRoomView(item roomInstance, install bool) (roomdirectory.RoomView, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.draining || !r.LeaseActive() {
		return roomdirectory.RoomView{}, netcode.ErrRoomLocked
	}
	if item.room.Closed() {
		return roomdirectory.RoomView{}, netcode.ErrRoomClosed
	}
	if item.parentRoom != "" {
		parent := r.items[item.parentRoom].room
		if parent == nil || parent.Closed() || parent.Terminating() {
			return roomdirectory.RoomView{}, netcode.ErrRoomLocked
		}
	}
	if install {
		r.items[item.room.Name()] = item
		r.indexPersonalMap(item)
	}
	return r.view(item), nil
}

func (r *Rooms) stopUnpublishedRoom(item roomInstance, cleanup bool) {
	_ = r.network.RemoveRoom(item.room.Name())
	if cleanup || !item.room.Closed() {
		// Retain the retiring runtime until Reap has confirmed its removal.
		r.mu.Lock()
		r.items[item.room.Name()] = item
		r.mu.Unlock()
	}
}
