package admission

import (
	"context"
	"errors"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type SeatLocation = roomdirectory.SeatLocation

// Locate resolves a seat for a live game login.
func (r Seats) Locate(ctx context.Context, room, character, account, session string, checkpointLagSeconds int64) (SeatLocation, error) {
	location, err := roomdirectory.New(r.db).LocateSeat(ctx, room, character, account, session, checkpointLagSeconds)
	if errors.Is(err, roomdirectory.ErrNotFound) {
		return SeatLocation{}, ErrNotFound
	}
	return location, err
}
