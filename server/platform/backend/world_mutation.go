package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

// UpdateMemberWorld serializes the member's operation with seat changes and
// host reassignment. Domain receipts share the revision's transaction.
// A nil replacement republishes the current revision after commit.
func (r *Rooms) UpdateMemberWorld(ctx context.Context, room, account, character, mode string, mutate func(*sql.Tx, WorldSnapshot) (json.RawMessage, error)) error {
	if mutate == nil {
		return ErrInvalid
	}
	return r.UpdateMemberWorldAs(ctx, room, account, character, mode,
		func(tx *sql.Tx, world WorldSnapshot, _ MemberRoom) (json.RawMessage, error) { return mutate(tx, world) })
}

func (r *Rooms) UpdateMemberWorldAs(ctx context.Context, room, account, character, mode string,
	mutate func(*sql.Tx, WorldSnapshot, MemberRoom) (json.RawMessage, error)) error {
	if mutate == nil {
		return ErrInvalid
	}
	return r.WithMember(room, account, character, func(member MemberRoom) error {
		if member.Room.Mode != mode || member.Room.WorldID == "" {
			return ErrNotFound
		}
		return r.updateWorld(ctx, member, func(tx *sql.Tx, world WorldSnapshot) (json.RawMessage, error) {
			return mutate(tx, world, member)
		})
	})
}

func (r *Rooms) updateWorld(ctx context.Context, member MemberRoom, mutate func(*sql.Tx, WorldSnapshot) (json.RawMessage, error)) error {
	world, err := InTx(ctx, r.store, func(tx *sql.Tx) (WorldSnapshot, error) {
		if host := r.directory; host != nil {
			var id string
			err := tx.QueryRowContext(ctx, `SELECT h.id FROM hosted_rooms r
				JOIN room_hosts h ON r.host_id = h.id WHERE r.id = $1 AND r.world_id = $2
				AND h.id = $3 AND h.incarnation = $4 AND h.lease_until > clock_timestamp() FOR UPDATE OF h, r`,
				member.Room.ID, member.Room.WorldID, host.node.ID, host.incarnation).Scan(&id)
			if IsMissing(err) {
				return WorldSnapshot{}, roomdirectory.ErrUnavailable
			}
			if err != nil {
				return WorldSnapshot{}, err
			}
		}
		world, err := scanWorld(tx.QueryRowContext(ctx, `SELECT `+worldColumns+` FROM world_states WHERE id = $1 FOR UPDATE`, member.Room.WorldID))
		if err != nil {
			return WorldSnapshot{}, err
		}
		input := world
		input.Data = slices.Clone(world.Data)
		data, err := mutate(tx, input)
		if err != nil || data == nil {
			return world, err
		}
		if len(data) > netcode.MaxWorldStateBytes || !json.Valid(data) {
			return WorldSnapshot{}, ErrInvalid
		}
		world.Data, world.Revision = data, world.Revision+1
		var size int
		err = tx.QueryRowContext(ctx, `UPDATE world_states SET state_data = $1, revision = $2 WHERE id = $3
			RETURNING octet_length(state_data::text)`, world.Data, world.Revision, world.ID).Scan(&size)
		if err == nil && size > netcode.MaxWorldStateBytes {
			return WorldSnapshot{}, ErrInvalid
		}
		return world, err
	})
	if err != nil {
		return err
	}
	if err := member.room.OfferWorldState(world.Revision, world.Data); !errors.Is(err, netcode.ErrRoomClosed) {
		return err
	}
	return nil
}
