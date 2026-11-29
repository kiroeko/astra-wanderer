package backend

import (
	"context"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type PersonalResultSource = roomdirectory.PersonalResultSource
type PersonalResultAuthority = roomdirectory.PersonalResultAuthority

const (
	PersonalResultFenced  = roomdirectory.PersonalResultFenced
	PersonalResultLive    = roomdirectory.PersonalResultLive
	PersonalResultRetired = roomdirectory.PersonalResultRetired
)

func (p PersonalRoom) ResultSource() PersonalResultSource {
	source := PersonalResultSource{World: p.WorldID, Room: p.RoomID, Mode: p.Mode, Host: p.rooms.node.ID,
		Recoverable: p.RecoveryEnabled}
	if p.rooms.directory != nil {
		source.Incarnation = p.rooms.directory.incarnation
	}
	return source
}

type personalResultReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func waitForRetiredResults(ctx context.Context, db personalResultReader, world, mode string) error {
	return directoryError(roomdirectory.WaitForRetiredResults(ctx, db, world, mode))
}

func resolveRetiredResults(ctx context.Context, tx *sql.Tx, world, mode string) error {
	return directoryError(roomdirectory.ResolveRetiredResultsTx(ctx, tx, world, mode))
}

func resultTicks(through netcode.Tick, ordered []netcode.Tick) []int64 {
	ticks := make([]int64, 0, len(ordered))
	for _, tick := range ordered {
		if tick > 0 && tick <= through {
			ticks = append(ticks, int64(tick))
		}
	}
	return ticks
}

func (s *Store) retireLocalResults(ctx context.Context, source PersonalResultSource, epoch uint64, through netcode.Tick, ordered []netcode.Tick) error {
	ticks := resultTicks(through, ordered)
	if len(ticks) == 0 {
		return nil
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, roomdirectory.RetireLocalResultsTx(ctx, tx, source, epoch, through, ticks)
	})
	return err
}

// SignalPersonalResult routes a delivery decision only to the accepting local
// room incarnation. A recovered or replacement source starts from its image.
func (r *Rooms) SignalPersonalResult(ctx context.Context, source PersonalResultSource, epoch uint64, name string, payload []byte) error {
	if r.node.ID != source.Host || r.directory != nil && r.directory.incarnation != source.Incarnation || !r.LeaseActive() {
		return nil
	}
	room, found := r.localRoom(source.Room)
	if !found || room.Epoch() != epoch {
		return nil
	}
	_, err := room.Signal(ctx, name, payload)
	if errors.Is(err, netcode.ErrRoomClosed) {
		return nil
	}
	return err
}
