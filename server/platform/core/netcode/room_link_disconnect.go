package netcode

import "context"

// ConnectedLink identifies one welcomed transport of a logical seat.
type ConnectedLink struct {
	Actor   ActorID `json:"actor"`
	Version uint64  `json:"version"`
}

func (r *Room) ConnectedLink(ctx context.Context, principal string) (ConnectedLink, error) {
	return callRoom(ctx, r, func(_ *TickInput) (ConnectedLink, error) {
		s := r.identities[principal]
		if !connectedSeatLink(s) {
			return ConnectedLink{}, nil
		}
		return ConnectedLink{s.id, s.linkVersion}, nil
	})
}

func connectedSeatLink(s *seat) bool {
	return s != nil && s.peer != nil && s.welcomed && !s.peer.gone.Load() && !s.peer.stop.Load()
}

const (
	SeatSessionDisconnected SeatLeaveReason = "session_disconnected"
	SeatSessionMaintenance  SeatLeaveReason = "session_maintenance"
)

// DisconnectLink closes a specific active transport while preserving its
// logical seat and standard reconnect grace. A replacement link never matches.
func (r *Room) DisconnectLink(ctx context.Context, principal string, exact ConnectedLink, reason SeatLeaveReason) error {
	if reason != SeatSessionDisconnected && reason != SeatSessionMaintenance {
		return ErrInvalidAdmission
	}
	_, err := callRoom(ctx, r, func(input *TickInput) (struct{}, error) {
		s := r.identities[principal]
		if !connectedSeatLink(s) || s.id != exact.Actor || s.linkVersion != exact.Version {
			return struct{}{}, nil
		}
		p := s.peer
		if err := r.disconnectSeat(s, input.Tick, RoomPluginLinkLost); err != nil {
			return struct{}{}, err
		}
		p.stop.Store(true)
		r.observeSeat(s, input.Tick, SeatLinkDisconnected, reason)
		return struct{}{}, nil
	})
	return err
}
