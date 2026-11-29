package backend

import (
	"context"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

// ReconnectHold looks up a local disconnected seat for trusted game code.
// The result is tied to one room, one actor and its last physical link.
func (r *Rooms) ReconnectHold(ctx context.Context, roomID, character string) (netcode.ReconnectHold, error) {
	release, err := r.lockCharacterTransitions(ctx, true, character)
	if err != nil {
		return netcode.ReconnectHold{}, err
	}
	defer release()
	if !r.LeaseActive() {
		return netcode.ReconnectHold{}, roomdirectory.ErrUnavailable
	}
	placed := r.placementOf(character)
	if placed.room == nil || placed.room.Name() != roomID {
		return netcode.ReconnectHold{}, nil
	}
	return placed.room.ReconnectHold(ctx, character)
}

// ReleaseReconnectHold ends an exact managed hold. For a clustered room it
// confirms durable release under the current host lease before reporting
// success. An older checkpoint containing this seat cannot resurrect it.
func (r *Rooms) ReleaseReconnectHold(ctx context.Context, roomID, character string, hold netcode.ReconnectHold) (bool, error) {
	release, err := r.lockCharacterTransitions(ctx, true, character)
	if err != nil {
		return false, err
	}
	defer release()
	if !r.LeaseActive() {
		return false, roomdirectory.ErrUnavailable
	}
	placed := r.placementOf(character)
	if placed.room == nil || placed.room.Name() != roomID {
		return false, nil
	}
	if placed.passage != nil && !placed.passage.committed {
		return false, netcode.ErrRoomBusy
	}
	firstValidTick, err := placed.room.ReleaseReconnectHold(ctx, character, hold)
	if err != nil || firstValidTick == 0 {
		return false, err
	}
	placed.reconnectReleaseTick = firstValidTick
	r.setPlacement(character, placed)
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	if err := r.releaseSeat(work, roomID, character); err != nil {
		return false, err
	}
	return true, nil
}
