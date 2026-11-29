package backend

import (
	"context"
	"database/sql"
	"sync/atomic"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

// A control gate covers one live room. The previous policy remains visible
// locally while a successfully committed policy is being installed.
type roomControlGate struct {
	lock    chan struct{}
	pending atomic.Pointer[roomControlInstallation]
}

type roomControlInstallation struct {
	actor, key string
	admission  *RoomAdmissionUpdate
	previous   roomdirectory.Occupancy
}

func newRoomControlGate() *roomControlGate {
	return &roomControlGate{lock: make(chan struct{}, 1)}
}

func (r *Rooms) controlledRoom(id string) (roomInstance, error) {
	r.mu.RLock()
	item, found := r.items[id]
	r.mu.RUnlock()
	if !found || item.control == nil || item.room.Closed() {
		return roomInstance{}, ErrNotFound
	}
	return item, nil
}

// A database wait under the room's gate leaves other rooms available.
func (r *Rooms) lockRoomControl(ctx context.Context, id string) (func(), error) {
	item, err := r.controlledRoom(id)
	if err != nil {
		return nil, err
	}
	select {
	case item.control.lock <- struct{}{}:
		return r.repairLockedRoomControl(ctx, id, item)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// A linked transfer already has the host-wide seat lock. It can wait for
// neither a room edit nor a direct reservation holding this room's gate.
func (r *Rooms) tryRoomControl(ctx context.Context, id string) (func(), error) {
	item, err := r.controlledRoom(id)
	if err != nil {
		return nil, err
	}
	select {
	case item.control.lock <- struct{}{}:
		if item.control.pending.Load() != nil {
			<-item.control.lock
			return nil, netcode.ErrRoomBusy
		}
		return func() { <-item.control.lock }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
		return nil, netcode.ErrRoomBusy
	}
}

func (r *Rooms) repairLockedRoomControl(ctx context.Context, id string, item roomInstance) (func(), error) {
	release := func() { <-item.control.lock }
	install := item.control.pending.Load()
	if install == nil {
		return release, nil
	}
	// An interrupted COMMIT response can leave either outcome. The row lock
	// waits for PostgreSQL to decide before this room uses its policy again.
	record, err := readRoomControl(ctx, r.controlStore().db, install.actor, install.key, true)
	if err == nil && record.Status == roomControlApplied {
		err = r.installRoomControl(ctx, id, item, *record.Room, install.admission)
	} else if err == nil || IsMissing(err) {
		item.control.pending.Store(nil)
		err = nil
	}
	if err != nil {
		release()
		return nil, err
	}
	return release, nil
}

func (r *Rooms) prepareRoomControl(id, requester string, manage bool, input roomControlInput) (roomInstance, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	item, err := r.editableRoomLocked(id, requester, manage)
	if err != nil {
		return roomInstance{}, err
	}
	mode := r.modes[item.definition.Mode]
	if change := input.listing; change != nil {
		if change.Labels == nil && change.Unlisted == nil || !mode.validLabels(change.Labels) {
			return roomInstance{}, ErrInvalid
		}
		if change.Unlisted != nil && !*change.Unlisted && (item.parentRoom != "" || item.definition.Personal) {
			return roomInstance{}, ErrForbidden
		}
	}
	if change := input.admission; change != nil {
		if change.ReservationSeconds != nil && (*change.ReservationSeconds < 1 ||
			*change.ReservationSeconds > int(netcode.MaxReservationTTL/time.Second)) {
			return roomInstance{}, ErrInvalid
		}
		if change.Capacity == nil && change.Accepting == nil && change.ReservationSeconds == nil ||
			change.Capacity != nil && (*change.Capacity < 1 || *change.Capacity > mode.Options.Config.MaxPlayers) {
			return roomInstance{}, netcode.ErrInvalidAdmission
		}
		if r.draining && change.Accepting != nil && *change.Accepting {
			return roomInstance{}, netcode.ErrRoomLocked
		}
	}
	return item, nil
}

func (r *Rooms) checkPendingRoomControl(ctx context.Context, room string) error {
	if store := r.controlStore(); store != nil {
		return requireNoPendingRoomControl(ctx, store.db, room, r.controlAuthority())
	}
	return nil
}

func (r *Rooms) installRoomControl(ctx context.Context, id string, item roomInstance, view roomdirectory.RoomView, update *RoomAdmissionUpdate) error {
	if update != nil {
		if !r.LeaseActive() {
			return roomdirectory.ErrUnavailable
		}
		if err := applyRoomAdmission(ctx, item, *update); err != nil {
			return err
		}
	}
	r.installRoomListing(id, item, view.CreateRoom)
	return nil
}

func (r *Rooms) installRoomListing(id string, item roomInstance, definition roomdirectory.CreateRoom) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if current, found := r.items[id]; found && current.room == item.room {
		current.definition = definition
		r.items[id] = current
		item.control.pending.Store(nil)
	}
}

func (r *Rooms) publishRoomControlTx(ctx context.Context, tx *sql.Tx, view roomdirectory.RoomView,
	input roomControlInput,
) (roomdirectory.RoomView, error) {
	var occupancy *roomdirectory.Occupancy
	if update := input.admission; update != nil {
		if update.Capacity != nil {
			view.Capacity = *update.Capacity
		}
		if update.ReservationSeconds != nil {
			view.ReservationSeconds = *update.ReservationSeconds
		}
		if update.Accepting != nil {
			view.Accepting = *update.Accepting
		}
		value := roomdirectory.RoomOccupancy(view)
		occupancy = &value
	}
	if d := r.directory; d != nil {
		return d.projection().UpdateSettingsTx(ctx, tx, d.node.ID, d.incarnation, view.ID, input.listing, occupancy)
	}
	if input.listing != nil {
		view.CreateRoom = input.listing.Apply(view.CreateRoom)
	}
	return view, nil
}
