package backend

import (
	"context"
	"database/sql"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

// The gate covers only one live room. A pending install records a listing whose
// commit outcome needs to be read before using the local listing again.
type roomControlGate struct {
	lock           chan struct{}
	pendingListing *roomListingInstallation
}

type roomListingInstallation struct {
	actor, key string
}

func newRoomControlGate() *roomControlGate {
	return &roomControlGate{lock: make(chan struct{}, 1)}
}

// lockRoomControl serializes configuration and filtered admission for just
// one runtime room. A database wait here leaves other rooms available.
func (r *Rooms) lockRoomControl(ctx context.Context, id string) (func(), error) {
	r.mu.RLock()
	item, found := r.items[id]
	r.mu.RUnlock()
	if !found || item.control == nil || item.room.Closed() {
		return nil, ErrNotFound
	}
	select {
	case item.control.lock <- struct{}{}:
		release := func() { <-item.control.lock }
		if err := r.repairRoomListing(ctx, id, item); err != nil {
			release()
			return nil, err
		}
		return release, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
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
		if change.Unlisted != nil && !*change.Unlisted && item.parentRoom != "" {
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

// A failed COMMIT acknowledgement does not tell us whether PostgreSQL
// committed. Read the durable operation under a row lock to wait for its
// outcome before another room edit or filtered reservation starts.
func (r *Rooms) repairRoomListing(ctx context.Context, id string, item roomInstance) error {
	install := item.control.pendingListing
	if install == nil {
		return nil
	}
	record, err := readRoomControl(ctx, r.controlStore().db, install.actor, install.key, true)
	if err != nil && !IsMissing(err) {
		return err
	}
	if record.Status == roomControlApplied {
		r.installRoomListing(id, item, record.Room.CreateRoom)
	}
	item.control.pendingListing = nil
	return nil
}

func (r *Rooms) installRoomListing(id string, item roomInstance, definition roomdirectory.CreateRoom) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if current, found := r.items[id]; found && current.room == item.room {
		current.definition = definition
		r.items[id] = current
	}
}

func (r *Rooms) publishRoomControlTx(ctx context.Context, tx *sql.Tx, view roomdirectory.RoomView,
	input roomControlInput, operation string,
) (roomdirectory.RoomView, error) {
	if input.listing == nil {
		if d := r.directory; d != nil {
			return view, d.publishOccupancyTx(ctx, tx, view, operation)
		}
		return view, nil
	}
	if d := r.directory; d != nil {
		var err error
		view.CreateRoom, err = d.projection().UpdateListingTx(ctx, tx, d.node.ID, d.incarnation, view.ID, *input.listing)
		return view, err
	}
	view.CreateRoom = input.listing.Apply(view.CreateRoom)
	return view, nil
}
