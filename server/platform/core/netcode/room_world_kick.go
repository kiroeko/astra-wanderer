package netcode

import (
	"errors"
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

func normalizeWorldKicks(actors []ActorID, input TickInput, maxPlayers int) ([]ActorID, error) {
	if len(actors) > maxPlayers {
		return nil, fmt.Errorf("too many world kicks at tick %d", input.Tick)
	}
	actors = slices.Clone(actors)
	slices.Sort(actors)
	var previous ActorID
	for _, id := range actors {
		if id <= previous || !slices.ContainsFunc(input.Players, func(player PlayerInput) bool { return player.Actor == id }) {
			return nil, fmt.Errorf("invalid world kick target %d at tick %d", id, input.Tick)
		}
		previous = id
	}
	return actors, nil
}

// The committed frame can close seats without first borrowing their pending
// authority inputs. The world receives departures as part of the next tick.
func (r *Room) applyWorldKicks(actors []ActorID) error {
	var failures []error
	for _, id := range actors {
		seat := r.seats[id]
		if seat.peer != nil {
			seat.peer.fail(wire.FailureCode_FAILURE_CODE_KICKED)
		}
		r.nextSeats = append(r.nextSeats, SeatChange{Actor: id})
		if err := r.detachSeat(seat, r.tick, RoomPluginWorldKick); err != nil {
			failures = append(failures, err)
		}
	}
	r.updateOccupancy()
	return errors.Join(failures...)
}

func validateRecordedWorldKicks(previous Frame, input TickInput) error {
	for _, id := range previous.KickActors {
		changes := 0
		for _, change := range input.Seats {
			if change.Actor == id {
				if change.Join {
					return fmt.Errorf("kicked actor %d cannot join again at tick %d", id, input.Tick)
				}
				changes++
			}
		}
		if changes != 1 || slices.ContainsFunc(input.Players, func(player PlayerInput) bool { return player.Actor == id }) {
			return fmt.Errorf("missing or inconsistent world kick departure for actor %d at tick %d", id, input.Tick)
		}
	}
	return nil
}
