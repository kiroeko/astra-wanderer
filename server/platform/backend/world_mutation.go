package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// UpdateMemberWorld fences the member's room while committing its world revision.
// Domain receipts share the revision's transaction.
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
		if err := r.fenceMemberRoom(ctx, tx, member); err != nil {
			return WorldSnapshot{}, err
		}
		world, err := scanWorld(tx.QueryRowContext(ctx, `SELECT `+worldColumns+` FROM world_states WHERE id = $1 FOR UPDATE`, member.Room.WorldID))
		if err != nil {
			return WorldSnapshot{}, err
		}
		input := world
		input.Data = slices.Clone(world.Data)
		data, err := mutate(tx, input)
		if err != nil {
			return world, err
		}
		if err := member.checkSeat(); err != nil || data == nil {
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
