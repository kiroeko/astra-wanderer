package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

// UpdateMemberWorld fences the member's room while committing its world revision.
// Domain receipts share the revision's transaction.
// A nil replacement republishes the current revision after commit.
func (r *Rooms) UpdateMemberWorld(ctx context.Context, room, account, character, mode string, mutate func(*sql.Tx, worlds.Snapshot) (json.RawMessage, error)) error {
	if mutate == nil {
		return ErrInvalid
	}
	return r.WithMember(room, account, character, func(member MemberRoom) error {
		if member.Room.Mode != mode || member.Room.WorldID == "" {
			return ErrNotFound
		}
		return r.updateWorld(ctx, member, mutate)
	})
}

// UpdateEditableMemberWorld checks the visit and edit grant in the same
// transaction as the personal world write.
func (r *Rooms) UpdateEditableMemberWorld(ctx context.Context, room string, caller Identity, character string,
	mutate func(*sql.Tx, worlds.Snapshot, MemberRoom) (json.RawMessage, error)) error {
	if mutate == nil {
		return ErrInvalid
	}
	return r.WithMember(room, caller.ID, character, func(member MemberRoom) error {
		if member.Room.WorldID == "" {
			return ErrNotFound
		}
		return r.updateWorld(ctx, member, func(tx *sql.Tx, world worlds.Snapshot) (json.RawMessage, error) {
			if err := r.requirePersonalMemberTx(ctx, tx, member, caller, character); err != nil {
				return nil, err
			}
			allowed, err := canEditWorldTx(ctx, tx, world.ID, caller.ID)
			if err != nil {
				return nil, err
			}
			if !allowed {
				return nil, ErrForbidden
			}
			return mutate(tx, world, member)
		})
	})
}

func (r *Rooms) updateWorld(ctx context.Context, member MemberRoom, mutate func(*sql.Tx, worlds.Snapshot) (json.RawMessage, error)) error {
	world, err := InTx(ctx, r.store, func(tx *sql.Tx) (worlds.Snapshot, error) {
		if err := r.fenceMemberRoom(ctx, tx, member); err != nil {
			return worlds.Snapshot{}, err
		}
		world, err := worlds.LockTx(ctx, tx, member.Room.WorldID)
		if err != nil {
			return worlds.Snapshot{}, WorldStateError(err)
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
		updated, err := worlds.SaveTx(ctx, tx, world, data)
		return updated, WorldStateError(err)
	})
	if err != nil {
		return err
	}
	if err := member.room.OfferWorldState(world.Revision, world.Data); !errors.Is(err, netcode.ErrRoomClosed) {
		return err
	}
	return nil
}
