package netcode

import "time"

type SeatLifecycleKind string

const (
	SeatJoined           SeatLifecycleKind = "joined"
	SeatResumed          SeatLifecycleKind = "resumed"
	SeatLeft             SeatLifecycleKind = "left"
	SeatLinkDisconnected SeatLifecycleKind = "link_disconnected"
)

type SeatLeaveReason string

const (
	SeatExplicitLeave  SeatLeaveReason = "left"
	SeatResumeExpired  SeatLeaveReason = "resume_expired"
	SeatResumeReleased SeatLeaveReason = "resume_released"
	SeatRoomClosed     SeatLeaveReason = "room_closed"
	SeatRoomFailed     SeatLeaveReason = "room_failed"
	SeatAuthorityLost  SeatLeaveReason = "authority_lost"
	SeatWorldKick      SeatLeaveReason = "kicked"
)

// SeatLifecycleEvent identifies an observation made by the authority. Epoch,
// Actor and Sequence preserve one seat's order independently of delivery.
type SeatLifecycleEvent struct {
	Room       string
	Epoch      uint64
	Actor      ActorID
	Principal  string // Authenticated actor identifier, not written to automatic seat analytics.
	Sequence   uint64
	Link       uint64
	Tick       Tick
	Kind       SeatLifecycleKind
	Reason     SeatLeaveReason
	ObservedAt time.Time
}

func (r *Room) observeSeat(s *seat, tick Tick, kind SeatLifecycleKind, reason SeatLeaveReason) {
	if r.observeSeats == nil {
		return
	}
	s.lifecycleSequence++
	defer func() {
		if recover() != nil {
			r.seatObserverFailures.Add(1)
		}
	}()
	r.observeSeats(SeatLifecycleEvent{
		Room: r.name, Epoch: r.epoch, Actor: s.id, Principal: s.principal, Sequence: s.lifecycleSequence,
		Link: s.linkVersion, Tick: tick, Kind: kind, Reason: reason, ObservedAt: time.Now().UTC(),
	})
}
