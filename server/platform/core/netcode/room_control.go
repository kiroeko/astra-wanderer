package netcode

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

const (
	seatTicketBytes       = 32
	DefaultReservationTTL = 20 * time.Second
	MaxReservationTTL     = 2 * time.Minute
)

var (
	ErrRoomClosed        = errors.New("room is closed")
	ErrRoomLocked        = errors.New("room is not accepting reservations")
	ErrRoomFull          = errors.New("room has no free seats")
	ErrRoomBusy          = errors.New("room control queue is full")
	ErrIdentityInUse     = errors.New("identity already holds a room seat")
	ErrInvalidAdmission  = errors.New("invalid seat admission")
	ErrReservationsOff   = errors.New("room is using direct admission")
	ErrInvalidWorldState = errors.New("invalid world state input")
)

const MaxWorldStateBytes = 32 << 10

// SetRecordInterval schedules automatic record publication every interval ticks.
// Its first deadline is interval ticks after the control is applied. Zero pauses
// new automatic publications. Already scheduled views and in-flight pages drain.
// Call from outside the room's synchronous callbacks.
func (r *Room) SetRecordInterval(ctx context.Context, interval uint32) error {
	_, err := callRoom(ctx, r, func(input *TickInput) (struct{}, error) {
		r.recordInterval = Tick(interval)
		r.nextRecordPublish = input.Tick + r.recordInterval
		return struct{}{}, nil
	})
	return err
}

// PublishRecordsNow requests record publication on the tick applying the control.
// A seat that is still transferring an earlier revision catches up to the latest
// authoritative view once that transfer drains. Requests on the same tick
// coalesce, and the periodic deadline stays unchanged. The call returns after
// scheduling the request. Call from outside the room's synchronous callbacks.
func (r *Room) PublishRecordsNow(ctx context.Context) error {
	_, err := callRoom(ctx, r, func(input *TickInput) (struct{}, error) {
		r.recordPublishThrough = input.Tick
		return struct{}{}, nil
	})
	return err
}

// PublishRecordProjectionNow requests one disposable field publication on the
// tick applying the control. The reliable and periodic schedules are unchanged.
// Call from outside the room's synchronous callbacks.
func (r *Room) PublishRecordProjectionNow(ctx context.Context) error {
	_, err := callRoom(ctx, r, func(input *TickInput) (struct{}, error) {
		r.projectionRequested = input.Tick
		return struct{}{}, nil
	})
	return err
}

const maxInitialWorldDataBytes = 256 << 10

// StartWorld releases a deferred fresh room with one bounded first-tick input.
func (r *Room) StartWorld(data []byte) error {
	if r.Closed() {
		return ErrRoomClosed
	}
	if r.worldStart == nil || len(data) > maxInitialWorldDataBytes || !r.worldStartSet.CompareAndSwap(false, true) {
		return ErrInvalidWorldState
	}
	r.worldStart <- slices.Clone(data)
	return nil
}

// OfferWorldState publishes a complete committed state for the next tick.
// Publication is bounded to one revision. Slower or retried writes cannot
// replace newer data. The room copies the caller's bytes before retaining them.
func (r *Room) OfferWorldState(revision uint64, data []byte) error {
	if revision == 0 || len(data) > MaxWorldStateBytes {
		return ErrInvalidWorldState
	}
	if r.Closed() {
		return ErrRoomClosed
	}
	current := r.worldState.Load()
	if current != nil && current.Revision >= revision {
		return nil
	}
	state := &WorldStateInput{Revision: revision, Data: slices.Clone(data)}
	for current == nil || current.Revision < revision {
		if r.worldState.CompareAndSwap(current, state) {
			return nil
		}
		current = r.worldState.Load()
	}
	return nil
}

// OfferedWorldRevision lets a publisher skip loading data already queued or applied.
func (r *Room) OfferedWorldRevision() uint64 {
	if state := r.worldState.Load(); state != nil {
		return state.Revision
	}
	return 0
}

type RoomOccupancy struct {
	Capacity              int
	Connected             int
	Reconnecting          int
	Reserved              int
	Accepting             bool
	PendingWorldWork      bool
	ReservationTTL        time.Duration
	nextReservationExpiry time.Time
}

type MemberState string

const (
	MemberReserved     MemberState = "reserved"
	MemberConnected    MemberState = "connected"
	MemberReconnecting MemberState = "reconnecting"
)

type RoomMember struct {
	Principal string      `json:"character_id"`
	Actor     ActorID     `json:"actor_id"`
	State     MemberState `json:"state"`
	// LinkVersion is local to an actor and changes each time a transport takes its seat.
	LinkVersion uint64 `json:"-"`
}

func (r *Room) Members() []RoomMember {
	if r.Closed() {
		return nil
	}
	return slices.Clone(*r.members.Load())
}

func (r *Room) Occupancy() RoomOccupancy {
	view := *r.occupancy.Load()
	if r.Closed() {
		return RoomOccupancy{Capacity: view.Capacity, ReservationTTL: view.ReservationTTL}
	}
	view.Accepting = view.Accepting && r.termination.Load() == nil
	return view
}

// MayReserveNewSeat checks a published occupancy snapshot without taking
// the room loop. ReserveSeats is still the authority. A full snapshot with
// an elapsed reservation must reach that authority before being skipped.
func (r *Room) MayReserveNewSeat(now time.Time) bool {
	view := r.Occupancy()
	players := view.Connected + view.Reconnecting
	return view.Accepting && players < view.Capacity &&
		(players+view.Reserved < view.Capacity ||
			(!view.nextReservationExpiry.IsZero() && !now.Before(view.nextReservationExpiry)))
}

// EntryDeadline reports the fixed reservation deadline set at room creation.
func (r *Room) EntryDeadline() time.Time { return r.entryDeadline }

type SeatReservation struct {
	Ticket    [seatTicketBytes]byte
	ExpiresAt time.Time
}

type pendingSeat struct {
	admission   Admission
	grant       SeatReservation
	takeoverKey [32]byte
}

// ReserveSeats allocates the entire group, or leaves existing reservations as
// they were. Repeating a request for a pending identity returns its same grant.
// A zero TTL uses the room's policy at the time of reservation.
func (r *Room) ReserveSeats(ctx context.Context, admissions []Admission, ttl time.Duration) ([]SeatReservation, error) {
	return r.reserveSeats(ctx, admissions, ttl, true)
}

// ReplayReservations returns the original grant for every requested principal
// only if all still hold pending, unexpired reservations. It never issues a ticket.
func (r *Room) ReplayReservations(ctx context.Context, principals []string) ([]SeatReservation, error) {
	admissions := make([]Admission, len(principals))
	for i, principal := range principals {
		admissions[i].Principal = principal
	}
	return r.reserveSeats(ctx, admissions, 0, false)
}

func (r *Room) reserveSeats(ctx context.Context, admissions []Admission, ttl time.Duration, allowNew bool) ([]SeatReservation, error) {
	if !r.requireReservations {
		return nil, ErrReservationsOff
	}
	if len(admissions) == 0 || len(admissions) > r.config.MaxPlayers || ttl < 0 || ttl > MaxReservationTTL {
		return nil, ErrInvalidAdmission
	}
	owned := make([]Admission, len(admissions))
	identities := make(map[string]bool, len(admissions))
	for index, admission := range admissions {
		if !validAdmission(admission) || identities[admission.Principal] {
			return nil, ErrInvalidAdmission
		}
		identities[admission.Principal] = true
		owned[index] = admission
		owned[index].ActorData = slices.Clone(admission.ActorData)
	}
	return callRoom(ctx, r, func(_ *TickInput) ([]SeatReservation, error) {
		return r.reserve(owned, ttl, time.Now(), allowNew)
	})
}

// AdmissionUpdate changes the selected fields together on the room loop.
// Capacity is a reservation limit within the configured simulation budget.
type AdmissionUpdate struct {
	Capacity       *int
	Accepting      *bool
	ReservationTTL *time.Duration
}

// UpdateAdmission changes room policy for future reservations. Current seats,
// unexpired tickets and reconnect credentials retain their existing grants.
func (r *Room) UpdateAdmission(ctx context.Context, update AdmissionUpdate) error {
	if !r.requireReservations {
		return ErrReservationsOff
	}
	if update.Capacity == nil && update.Accepting == nil && update.ReservationTTL == nil {
		return ErrInvalidAdmission
	}
	var capacity int
	if update.Capacity != nil {
		capacity = *update.Capacity
		if capacity < 1 || capacity > r.config.MaxPlayers {
			return ErrInvalidAdmission
		}
	}
	var ttl time.Duration
	if update.ReservationTTL != nil {
		ttl = *update.ReservationTTL
		if ttl < time.Second || ttl > MaxReservationTTL || ttl%time.Second != 0 {
			return ErrInvalidAdmission
		}
	}
	hasAccepting := update.Accepting != nil
	accepting := hasAccepting && *update.Accepting
	_, err := callRoom(ctx, r, func(_ *TickInput) (struct{}, error) {
		if capacity != 0 {
			r.seatLimit = capacity
		}
		if ttl != 0 {
			r.reservationTTL = ttl
		}
		if hasAccepting {
			r.accepting = accepting
		}
		return struct{}{}, nil
	})
	return err
}

// SetAccepting controls new reservations. Unexpired reservations and reconnect
// credentials remain usable while the room is locked.
func (r *Room) SetAccepting(ctx context.Context, accepting bool) error {
	return r.UpdateAdmission(ctx, AdmissionUpdate{Accepting: &accepting})
}

// Leave releases a reservation or a seat, including disconnected seats. It is
// safe to repeat after the seat has gone.
func (r *Room) Leave(ctx context.Context, principal string) error {
	return r.leave(ctx, principal, wire.FailureCode_FAILURE_CODE_UNSPECIFIED)
}

// Evict ends the seat and sends the failure to its current connection.
func (r *Room) Evict(ctx context.Context, principal string, code wire.FailureCode) error {
	return r.leave(ctx, principal, code)
}

func (r *Room) leave(ctx context.Context, principal string, code wire.FailureCode) error {
	_, err := callRoom(ctx, r, func(input *TickInput) (struct{}, error) {
		for ticket, reservation := range r.reservations {
			if reservation.admission.Principal == principal {
				delete(r.reservations, ticket)
				r.membersChanged = true
				break
			}
		}
		if s := r.identities[principal]; s != nil {
			departure := RoomPluginLeft
			if code != wire.FailureCode_FAILURE_CODE_UNSPECIFIED {
				departure = RoomPluginWorldKick
				if s.peer != nil {
					s.peer.fail(code)
				}
			}
			return struct{}{}, r.removeSeat(s, input, departure)
		}
		return struct{}{}, nil
	})
	return err
}

func validAdmission(admission Admission) bool {
	return len(admission.Principal) > 0 && len(admission.Principal) <= 256 &&
		len(admission.ActorData) <= MaxSeatDataBytes && admission.Reconnect.valid()
}

func (r *Room) reserve(admissions []Admission, ttl time.Duration, now time.Time, allowNew bool) ([]SeatReservation, error) {
	if !r.accepting || r.waitingForResume || r.termination.Load() != nil {
		return nil, ErrRoomLocked
	}
	if allowNew {
		r.expireReservations(now)
	}
	existing := make(map[string]SeatReservation, len(r.reservations))
	for _, reservation := range r.reservations {
		if now.Before(reservation.grant.ExpiresAt) {
			existing[reservation.admission.Principal] = reservation.grant
		}
	}
	needed := 0
	for _, admission := range admissions {
		if r.identities[admission.Principal] != nil {
			return nil, ErrIdentityInUse
		}
		if _, found := existing[admission.Principal]; !found {
			needed++
		}
	}
	if needed != 0 && (!allowNew || !r.reservationDeadline.IsZero() && !now.Before(r.reservationDeadline) ||
		!r.entryDeadline.IsZero() && !now.Before(r.entryDeadline)) {
		return nil, ErrRoomLocked
	}
	pending := len(r.reservations) + needed
	if needed > 0 && (len(r.seats)+pending > r.seatLimit || uint64(r.nextActor)+uint64(pending) > 1<<31) {
		return nil, ErrRoomFull
	}
	fixedWindow := ttl == 0 && !r.entryDeadline.IsZero()
	if ttl == 0 {
		ttl = r.reservationTTL
	}
	grants := make([]SeatReservation, len(admissions))
	for index, admission := range admissions {
		grant, found := existing[admission.Principal]
		if !found {
			grant.ExpiresAt = now.Add(ttl)
			if fixedWindow || !r.entryDeadline.IsZero() && grant.ExpiresAt.After(r.entryDeadline) {
				grant.ExpiresAt = r.entryDeadline
			}
			if _, err := rand.Read(grant.Ticket[:]); err != nil {
				return nil, err
			}
		}
		grants[index] = grant
	}
	for index, grant := range grants {
		if _, found := existing[admissions[index].Principal]; !found {
			r.reservations[grant.Ticket] = pendingSeat{admission: admissions[index], grant: grant}
			r.membersChanged = true
		}
	}
	return grants, nil
}

func (r *Room) expireReservations(now time.Time) {
	for ticket, reservation := range r.reservations {
		if !now.Before(reservation.grant.ExpiresAt) {
			delete(r.reservations, ticket)
			r.membersChanged = true
		}
	}
}

func (r *Room) consumeReservation(ticketBytes []byte, now time.Time) (Admission, bool) {
	if len(ticketBytes) != seatTicketBytes {
		return Admission{}, false
	}
	ticket := [seatTicketBytes]byte(ticketBytes)
	reservation, found := r.reservations[ticket]
	if found {
		delete(r.reservations, ticket)
		r.membersChanged = true
	}
	return reservation.admission, found && now.Before(reservation.grant.ExpiresAt)
}

func (r *Room) removeSeat(s *seat, input *TickInput, departure RoomPluginDeparture) error {
	input.Seats = append(input.Seats, SeatChange{Actor: s.id})
	return r.detachSeat(s, input.Tick, departure)
}

func (r *Room) detachSeat(s *seat, tick Tick, departure RoomPluginDeparture) error {
	event := s.pluginPeer(tick)
	event.Departure = departure
	before := closePluginHooks(r.plugins.leave.before, event, tick)
	if s.peer != nil {
		s.peer.stop.Store(true)
		delete(r.byPeer, s.peer)
	}
	delete(r.seats, s.id)
	delete(r.byToken, s.resumeHash)
	delete(r.identities, s.principal)
	r.membersChanged = true
	r.membershipDirty = r.membershipDirty || s.membershipAdmitted
	if s.lifecycleSequence != 0 {
		reason := SeatExplicitLeave
		switch departure {
		case RoomPluginResumeExpired:
			reason = SeatResumeExpired
		case RoomPluginResumeReleased:
			reason = SeatResumeReleased
		case RoomPluginWorldKick:
			reason = SeatWorldKick
		}
		r.observeSeat(s, tick, SeatLeft, reason)
	}
	return errors.Join(before, closePluginHooks(r.plugins.leave.after, event, tick))
}

func (r *Room) updateOccupancy() {
	view := RoomOccupancy{
		Capacity: r.seatLimit, Accepting: r.accepting && !r.waitingForResume, Reserved: len(r.reservations), ReservationTTL: r.reservationTTL,
		Connected: len(r.byPeer), Reconnecting: len(r.seats) - len(r.byPeer), PendingWorldWork: r.pendingWorldWork,
	}
	previous := r.occupancy.Load()
	if r.membersChanged {
		members := make([]RoomMember, 0, len(r.reservations)+len(r.seats))
		for _, reservation := range r.reservations {
			members = append(members, RoomMember{Principal: reservation.admission.Principal, State: MemberReserved})
			expiry := reservation.grant.ExpiresAt
			if view.nextReservationExpiry.IsZero() || expiry.Before(view.nextReservationExpiry) {
				view.nextReservationExpiry = expiry
			}
		}
		for _, s := range r.seats {
			state := MemberConnected
			if s.peer == nil {
				state = MemberReconnecting
			}
			members = append(members, RoomMember{Principal: s.principal, Actor: s.id, State: state, LinkVersion: s.linkVersion})
		}
		slices.SortFunc(members, func(a, b RoomMember) int { return strings.Compare(a.Principal, b.Principal) })
		r.members.Store(&members)
		r.membersChanged = false
	} else if previous != nil {
		view.nextReservationExpiry = previous.nextReservationExpiry
	}
	if previous == nil || *previous != view {
		r.occupancy.Store(&view)
	}
}

func callRoom[T any](ctx context.Context, room *Room, call func(*TickInput) (T, error)) (T, error) {
	type result struct {
		value T
		err   error
	}
	var zero T
	reply := make(chan result, 1)
	const (
		queued = iota
		applying
		canceled
	)
	var phase atomic.Int32
	if room.Closed() {
		return zero, ErrRoomClosed
	}
	select {
	case room.control <- func(input *TickInput) error {
		if !phase.CompareAndSwap(queued, applying) {
			return nil
		}
		value, err := call(input)
		if err != nil {
			var failure *roomPluginError
			if errors.As(err, &failure) {
				return err // The caller observes closure and the room retains the cause.
			}
		}
		room.updateOccupancy()
		reply <- result{value, err}
		return nil
	}:
	case <-ctx.Done():
		return zero, ctx.Err()
	case <-room.done:
		return zero, ErrRoomClosed
	default:
		return zero, ErrRoomBusy
	}
	select {
	case out := <-reply:
		return out.value, out.err
	case <-room.done:
		return zero, ErrRoomClosed
	case <-ctx.Done():
		if phase.CompareAndSwap(queued, canceled) {
			return zero, ctx.Err()
		}
	}
	// Once a call starts, report the committed result even if the caller timed
	// out. Room control callbacks only mutate in-memory room state.
	select {
	case out := <-reply:
		return out.value, out.err
	case <-room.done:
		return zero, ErrRoomClosed
	}
}
