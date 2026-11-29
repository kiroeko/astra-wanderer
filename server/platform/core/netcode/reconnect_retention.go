package netcode

import (
	"context"
	"time"
)

// MaxReconnectRetention bounds the time a disconnected seat can block
// capacity, including holds that the trusted room owner can release.
const MaxReconnectRetention = 10 * time.Minute

// ReconnectRetention is a trusted admission setting. Zero uses the room's
// default; a non-zero Duration caps this seat's wait on each disconnect.
// Managed lets the room owner release an awaiting link before its deadline.
type ReconnectRetention struct {
	Duration time.Duration
	Managed  bool
}

func (p ReconnectRetention) valid() bool {
	return p.Duration >= 0 && p.Duration <= MaxReconnectRetention && (!p.Managed || p.Duration > 0)
}

func (p ReconnectRetention) ticks(config RoomConfig) Tick {
	if p.Duration == 0 {
		return Tick(config.ResumeTicks)
	}
	return retentionTicks(p.Duration, config.TicksPerSecond)
}

func (p ReconnectRetention) duration(config RoomConfig) time.Duration {
	if p.Duration == 0 {
		return tickRetention(Tick(config.ResumeTicks), config.TicksPerSecond)
	}
	return p.Duration
}

func retentionTicks(duration time.Duration, rate uint32) Tick {
	return Tick((duration*time.Duration(rate) + time.Second - 1) / time.Second)
}

func tickRetention(ticks Tick, rate uint32) time.Duration {
	// Floor the conversion so rounding a wall deadline back up to whole
	// ticks never restores a longer simulation budget.
	return time.Duration(ticks) * time.Second / time.Duration(rate)
}

// A restored seat has an outer wall deadline even while its simulation tick
// is parked. Ordinary disconnects obey both the wall and the tick budget.
func (s *seat) reconnectBy() time.Time {
	if !s.resumeBy.IsZero() {
		return s.resumeBy
	}
	return s.reconnectDeadline
}

func (s *seat) reconnectExpired(tick Tick, now time.Time) bool {
	return !now.Before(s.reconnectBy()) || s.resumeBy.IsZero() && tick >= s.expires
}

// ReconnectHold identifies the last transport and the wall deadline of an
// awaiting seat. No resume credential is exposed.
type ReconnectHold struct {
	Link     ConnectedLink
	Deadline time.Time
	Managed  bool
	room     *Room
}

func (r *Room) ReconnectHold(ctx context.Context, principal string) (ReconnectHold, error) {
	return callRoom(ctx, r, func(_ *TickInput) (ReconnectHold, error) {
		s := r.identities[principal]
		if s == nil || s.peer != nil {
			return ReconnectHold{}, nil
		}
		return ReconnectHold{Link: ConnectedLink{s.id, s.linkVersion}, Deadline: s.reconnectBy(),
			Managed: s.reconnect.Managed, room: r}, nil
	})
}

// ReleaseReconnectHold ends a managed hold for one exact disconnected link.
// The queried handle is local to this runtime. A later room authority may
// reuse a link version when restoring a checkpoint, so it needs a fresh query.
// A nonzero result is the first tick whose checkpoint may omit the seat.
func (r *Room) ReleaseReconnectHold(ctx context.Context, principal string, hold ReconnectHold) (Tick, error) {
	if !validAdmission(Admission{Principal: principal}) {
		return 0, ErrInvalidAdmission
	}
	if hold.room != r {
		return 0, nil
	}
	link := hold.Link
	return callRoom(ctx, r, func(input *TickInput) (Tick, error) {
		s := r.identities[principal]
		if s == nil || s.peer != nil || s.id != link.Actor || s.linkVersion != link.Version || !s.reconnect.Managed {
			return 0, nil
		}
		return input.Tick, r.removeSeat(s, input, RoomPluginResumeReleased)
	})
}
