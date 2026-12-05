package netcode

import (
	"context"
	"errors"
	"time"
)

const MaxRoomTerminationGrace = time.Minute

type RoomTerminationReason string

const (
	RoomTerminationClosed       RoomTerminationReason = "room_closed"
	RoomTerminationHostShutdown RoomTerminationReason = "host_shutdown"
)

func (reason RoomTerminationReason) valid() bool {
	return reason == RoomTerminationClosed || reason == RoomTerminationHostShutdown
}

// RoomTermination is presented once to the authoritative world. DeadlineTick
// bounds the available ticks within the host's wall-clock deadline.
// A slow tick, cancellation or lease loss may end the room earlier.
type RoomTermination struct {
	Reason       RoomTerminationReason
	DeadlineTick Tick
}

type roomTerminationPlan struct {
	reason   RoomTerminationReason
	deadline time.Time
}

// Terminating reports whether this room accepted a planned stop.
func (r *Room) Terminating() bool { return r.termination.Load() != nil }

var (
	ErrInvalidRoomTermination = errors.New("invalid room termination plan")
	errRoomTerminationElapsed = errors.New("room termination deadline elapsed")
	errRoomAuthorityLost      = errors.New("room authority lost")
	errRoomVacated            = errors.New("room has no live players")
)

func (r *Room) vacated() bool {
	if !r.endWhenVacant || !r.hadLivePlayer || len(r.byPeer) != 0 || r.pendingWorldWork {
		return false
	}
	for _, seat := range r.seats {
		if seat.deviceHandoff {
			return false
		}
	}
	return true
}

// BeginTermination schedules one planned stop for a running room. It returns
// without waiting on the tick owner. The first plan retains its reason and
// deadline, and the caller can wait for Done or force close through the server.
// During the grace, reservations already granted and reattachments can finish.
func (r *Room) BeginTermination(reason RoomTerminationReason, deadline time.Time) error {
	remaining := time.Until(deadline)
	if !reason.valid() || remaining <= 0 || remaining > MaxRoomTerminationGrace {
		return ErrInvalidRoomTermination
	}
	if !r.started.Load() || r.Closed() {
		return ErrRoomClosed
	}
	plan := &roomTerminationPlan{reason, deadline}
	if r.termination.CompareAndSwap(nil, plan) {
		r.terminationWake <- struct{}{}
	}
	return nil
}

func (r *Room) checkTerminationTick(ctx context.Context) error {
	if r.active != nil && !r.active() {
		return errRoomAuthorityLost
	}
	if ctx.Err() != nil {
		return errRoomTerminationElapsed
	}
	return nil
}

func (plan roomTerminationPlan) notice(tick Tick, rate uint32) *RoomTermination {
	remaining := max(time.Until(plan.deadline), 0)
	ticks := Tick(remaining.Nanoseconds() * int64(rate) / int64(time.Second))
	return &RoomTermination{Reason: plan.reason, DeadlineTick: tick + ticks}
}

func validRecordedTermination(input TickInput, rate uint32) bool {
	notice := input.Termination
	return notice.Reason.valid() && notice.DeadlineTick >= input.Tick &&
		notice.DeadlineTick-input.Tick <= Tick(MaxRoomTerminationGrace/time.Second)*Tick(rate)
}
