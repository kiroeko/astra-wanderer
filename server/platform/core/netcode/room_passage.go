package netcode

import (
	"context"
	"slices"
	"time"
)

// SeatTransferWorld supplies the private, mode-defined part of a completed
// actor for a live handoff. The room calls it on its simulation thread.
type SeatTransferWorld interface {
	CaptureSeatTransfer(ActorID) ([]byte, error)
}

type SeatDeparture struct {
	ActorData       []byte
	FirstAbsentTick Tick
}

// DepartSeat captures and retires the exact source actor on one tick boundary.
// A rejected prepare leaves the source simulation and seat intact. Prepare must
// be an in-memory operation; storage and target admission run outside the loop.
func (r *Room) DepartSeat(ctx context.Context, principal string, actor ActorID,
	prepare func(ActorState, []byte) ([]byte, error)) (SeatDeparture, error) {
	if principal == "" || actor == 0 || prepare == nil {
		return SeatDeparture{}, ErrInvalidAdmission
	}
	return callRoom(ctx, r, func(input *TickInput) (SeatDeparture, error) {
		seat := r.identities[principal]
		if seat == nil || r.termination.Load() != nil || r.waitingForResume {
			return SeatDeparture{}, ErrInvalidAdmission
		}
		last, found := r.latest.controlledAt(r.tick, seat.id)
		world, transferable := r.world.(SeatTransferWorld)
		if !found || last.ID != actor || !transferable {
			return SeatDeparture{}, ErrInvalidAdmission
		}
		state, err := world.CaptureSeatTransfer(seat.id)
		if err != nil {
			return SeatDeparture{}, err
		}
		data, err := prepare(last.clone(), state)
		if err != nil {
			return SeatDeparture{}, err
		}
		if len(data) > MaxSeatDataBytes {
			return SeatDeparture{}, ErrInvalidAdmission
		}
		if err := r.removeSeat(seat, input, RoomPluginLeft); err != nil {
			return SeatDeparture{}, err
		}
		return SeatDeparture{ActorData: slices.Clone(data), FirstAbsentTick: input.Tick}, nil
	})
}

// SetReservationActorData installs a handoff state on the still-private exact
// target ticket. Reapplying it after a timeout leaves the ticket and TTL intact.
func (r *Room) SetReservationActorData(ctx context.Context, ticket [seatTicketBytes]byte, principal string, data []byte) error {
	if !r.requireReservations || principal == "" || len(data) > MaxSeatDataBytes {
		return ErrInvalidAdmission
	}
	data = slices.Clone(data)
	_, err := callRoom(ctx, r, func(_ *TickInput) (struct{}, error) {
		pending, found := r.reservations[ticket]
		if !found || !time.Now().Before(pending.grant.ExpiresAt) || pending.admission.Principal != principal || r.termination.Load() != nil {
			return struct{}{}, ErrInvalidAdmission
		}
		pending.admission.ActorData = data
		r.reservations[ticket] = pending
		return struct{}{}, nil
	})
	return err
}
