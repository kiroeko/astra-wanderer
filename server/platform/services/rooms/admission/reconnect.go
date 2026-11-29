package admission

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

// ReleaseAtCheckpointBoundary records an in-memory departure under the exact
// live room authority and fences earlier snapshots in the same write. It is
// safe when the durable seat is already gone.
func (r Seats) ReleaseAtCheckpointBoundary(ctx context.Context, authority HostAuthority, room, character string, firstValidTick uint64) error {
	return directory.New(r.db).ReleaseSeatAtCheckpointBoundary(ctx, authority.HostID, authority.Incarnation, room, character, firstValidTick)
}
