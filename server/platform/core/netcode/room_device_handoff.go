package netcode

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

var ErrSeatNotResumable = errors.New("the room no longer holds a resumable seat")

// RebindSeatTicket replaces an unused ticket without moving the expiration or
// changing its admission data. The same device replacement can read it again.
func (r *Room) RebindSeatTicket(ctx context.Context, principal string, hash [sha256.Size]byte) (SeatReservation, error) {
	if !validAdmission(Admission{Principal: principal}) || hash == [sha256.Size]byte{} {
		return SeatReservation{}, ErrInvalidAdmission
	}
	return callRoom(ctx, r, func(_ *TickInput) (SeatReservation, error) {
		now := time.Now()
		for key, pending := range r.reservations {
			if pending.admission.Principal != principal || !now.Before(pending.grant.ExpiresAt) {
				continue
			}
			if pending.takeoverKey == hash {
				return pending.grant, nil
			}
			if _, err := rand.Read(pending.grant.Ticket[:]); err != nil {
				return SeatReservation{}, err
			}
			delete(r.reservations, key)
			pending.takeoverKey = hash
			r.reservations[pending.grant.Ticket] = pending
			return pending.grant, nil
		}
		return SeatReservation{}, ErrSeatNotResumable
	})
}

// RebindSeatResume replaces one seat's reconnect credential at a tick boundary.
// A previously disconnected seat keeps its original wall and tick deadlines.
func (r *Room) RebindSeatResume(ctx context.Context, principal string, hash [sha256.Size]byte) (time.Time, error) {
	if !validAdmission(Admission{Principal: principal}) || hash == [sha256.Size]byte{} {
		return time.Time{}, ErrInvalidAdmission
	}
	return callRoom(ctx, r, func(input *TickInput) (time.Time, error) {
		s := r.identities[principal]
		now := time.Now()
		if s == nil || s.baselineTick == 0 || s.peer == nil && s.reconnectExpired(input.Tick, now) {
			return time.Time{}, ErrSeatNotResumable
		}
		if s.resumeHash != hash {
			if r.byToken[hash] != nil {
				return time.Time{}, ErrInvalidAdmission
			}
			if old := s.peer; old != nil {
				if err := r.disconnectSeat(s, input.Tick, RoomPluginLinkReplaced); err != nil {
					return time.Time{}, err
				}
				old.fail(wire.FailureCode_FAILURE_CODE_SESSION_REPLACED)
			}
			r.replaceSeatResumeHash(s, hash)
			s.deviceHandoff = true
		}
		if s.peer != nil {
			return now.Add(s.reconnect.duration(r.config)), nil
		}
		return s.reconnectBy(), nil
	})
}

// BindRecoveredSeatResume applies a durable replacement before publishing an
// offline recovery image. The original checkpoint may contain an older hash.
func (r *Room) BindRecoveredSeatResume(principal string, hash [sha256.Size]byte) error {
	s := r.identities[principal]
	if r.started.Load() || r.restoredCheckpoint == [sha256.Size]byte{} || s == nil ||
		hash == [sha256.Size]byte{} || r.byToken[hash] != nil && r.byToken[hash] != s {
		return ErrInvalidAdmission
	}
	r.replaceSeatResumeHash(s, hash)
	s.deviceHandoff = true
	return nil
}

func (r *Room) replaceSeatResumeHash(s *seat, hash [sha256.Size]byte) {
	delete(r.byToken, s.resumeHash)
	s.resumeHash = hash
	clear(s.token[:])
	r.byToken[hash] = s
}
