package backend

import (
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func (r *Rooms) recoveryGeneration(view roomdirectory.RoomView) string {
	if r.directory == nil || !r.directory.recoveryEnabled(view) {
		return ""
	}
	return r.directory.incarnation
}
