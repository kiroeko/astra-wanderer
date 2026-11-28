package netcode

import (
	"cmp"
	"slices"
	"sync"
)

const roomMembershipRetention = 64

// RoomSeatMembership is an admitted gameplay seat. A seat remains a member
// during its reconnect grace; unopened reservations are not members.
type RoomSeatMembership struct {
	Principal string
	Actor     ActorID
	State     MemberState
	Hidden    bool
}

// RoomMembershipChanges holds the atomic member changes published on one tick.
type RoomMembershipChanges struct {
	Joins   []RoomSeatMembership
	Updates []RoomSeatMembership
	Leaves  []RoomSeatMembership
}

// RoomMembershipView contains the current membership snapshot and, when
// retained, every change between the requested revision and that snapshot.
type RoomMembershipView struct {
	Revision uint64
	Members  []RoomSeatMembership
	Changes  []RoomMembershipChanges
	Reset    bool
	Changed  <-chan struct{}
}

type roomMembership struct {
	mu       sync.Mutex
	revision uint64
	members  []RoomSeatMembership // Ordered by actor, never modified once published.
	changed  chan struct{}
	history  []RoomMembershipChanges
}

// Membership returns a standalone snapshot when after is zero. A slow
// reader must reset to Members when the complete change range was evicted.
func (r *Room) Membership(after uint64) RoomMembershipView {
	m := &r.membership
	m.mu.Lock()
	view := RoomMembershipView{Revision: m.revision, Members: m.members, Changed: m.changed}
	view.Reset = after == 0 || after > m.revision || m.revision-after > roomMembershipRetention
	if !view.Reset {
		view.Changes = make([]RoomMembershipChanges, 0, m.revision-after)
		for n := after + 1; n <= m.revision; n++ {
			view.Changes = append(view.Changes, m.history[n%roomMembershipRetention])
		}
	}
	m.mu.Unlock()
	// Only immutable slice headers are copied under the lock. The room tick
	// does not wait for a slow reader copying the referenced data.
	view.Members = slices.Clone(view.Members)
	for i, update := range view.Changes {
		view.Changes[i] = RoomMembershipChanges{
			Joins: slices.Clone(update.Joins), Updates: slices.Clone(update.Updates), Leaves: slices.Clone(update.Leaves),
		}
	}
	return view
}

func (r *Room) publishMembership() {
	if !r.membershipDirty {
		return
	}
	r.membershipDirty = false
	next := make([]RoomSeatMembership, 0, len(r.seats))
	for _, seat := range r.seats {
		if !seat.membershipAdmitted {
			continue
		}
		state := MemberReconnecting
		if seat.peer != nil && seat.welcomed && !seat.peer.gone.Load() && !seat.peer.stop.Load() {
			state = MemberConnected
		}
		next = append(next, RoomSeatMembership{Principal: seat.principal, Actor: seat.id, State: state, Hidden: seat.membershipHidden})
	}
	slices.SortFunc(next, func(a, b RoomSeatMembership) int { return cmp.Compare(a.Actor, b.Actor) })
	r.membership.publish(next)
}

// Only the owning room goroutine publishes. Readers receive copies.
func (m *roomMembership) publish(next []RoomSeatMembership) {
	changes := diffRoomMembership(m.members, next)
	if len(changes.Joins)+len(changes.Updates)+len(changes.Leaves) == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.history == nil {
		m.history = make([]RoomMembershipChanges, roomMembershipRetention)
	}
	m.revision++
	m.members = next
	m.history[m.revision%roomMembershipRetention] = changes
	close(m.changed)
	m.changed = make(chan struct{})
}

func diffRoomMembership(before, after []RoomSeatMembership) RoomMembershipChanges {
	var changes RoomMembershipChanges
	for len(before) > 0 && len(after) > 0 {
		switch {
		case before[0].Actor < after[0].Actor:
			changes.Leaves, before = append(changes.Leaves, before[0]), before[1:]
		case after[0].Actor < before[0].Actor:
			changes.Joins, after = append(changes.Joins, after[0]), after[1:]
		default:
			if before[0] != after[0] {
				changes.Updates = append(changes.Updates, after[0])
			}
			before, after = before[1:], after[1:]
		}
	}
	changes.Leaves = append(changes.Leaves, before...)
	changes.Joins = append(changes.Joins, after...)
	return changes
}
