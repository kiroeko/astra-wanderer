package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

// UpdatePublicMemberWorld locks the live writer and their public seat before
// locking the world. The mutation can write assets and receipts in that transaction.
func (r *Rooms) UpdatePublicMemberWorld(ctx context.Context, room string, caller Identity, character, mode string,
	mutate func(*sql.Tx, worlds.Snapshot) (json.RawMessage, error)) error {
	if mutate == nil {
		return ErrInvalid
	}
	return r.WithMember(room, caller.ID, character, func(member MemberRoom) error {
		if member.Room.Mode != mode || member.Room.WorldID == "" {
			return ErrNotFound
		}
		if member.Room.Personal {
			return ErrForbidden
		}
		return r.updateWorld(ctx, member, func(tx *sql.Tx) error {
			if err := r.lockMemberAccessTx(ctx, tx, member, caller, character); err != nil {
				return err
			}
			_, err := r.lockPublicMemberCharacterTx(ctx, tx, member, caller, character)
			return err
		}, mutate)
	})
}

// UpdateEditableMemberWorld checks the visit and edit grant in the same
// transaction as the personal world write.
func (r *Rooms) UpdateEditableMemberWorld(ctx context.Context, room string, caller Identity, character string,
	mutate func(*sql.Tx, worlds.Snapshot, MemberRoom) (json.RawMessage, error)) error {
	if mutate == nil {
		return ErrInvalid
	}
	return r.UpdatePersonalMemberWorld(ctx, room, caller, character, func(tx *sql.Tx, world worlds.Snapshot, member MemberRoom,
		access worlds.MemberAccess) (json.RawMessage, error) {
		if !access.CanEdit {
			return nil, ErrForbidden
		}
		return mutate(tx, world, member)
	})
}

// UpdatePersonalMemberWorld locks the current visit and the world before
// invoking a gameplay write. The callback decides which operations need edit access.
func (r *Rooms) UpdatePersonalMemberWorld(ctx context.Context, room string, caller Identity, character string,
	mutate func(*sql.Tx, worlds.Snapshot, MemberRoom, worlds.MemberAccess) (json.RawMessage, error)) error {
	if mutate == nil {
		return ErrInvalid
	}
	return r.WithMember(room, caller.ID, character, func(member MemberRoom) error {
		if member.Room.WorldID == "" {
			return ErrNotFound
		}
		if !member.Room.Personal {
			return ErrForbidden
		}
		guard := func(tx *sql.Tx) error {
			if caller.ID != member.Room.Owner {
				// The world owner can receive an effect of a member's action.
				// Fence account removal before locking the world or its assets.
				var owner string
				err := tx.QueryRowContext(ctx, `SELECT id FROM accounts
					WHERE id=$1 AND deletion_requested_at IS NULL FOR SHARE`, member.Room.Owner).Scan(&owner)
				if IsMissing(err) {
					return ErrForbidden
				}
				if err != nil {
					return err
				}
			}
			return r.lockMemberAccessTx(ctx, tx, member, caller, character)
		}
		return r.updateWorld(ctx, member, guard, func(tx *sql.Tx, world worlds.Snapshot) (json.RawMessage, error) {
			if err := r.requirePersonalMemberTx(ctx, tx, member, caller, character); err != nil {
				return nil, err
			}
			scope := r.modes[member.Room.Mode].visitScope()
			allowed, err := canEditWorldTx(ctx, tx, world.ID, caller.ID, scope)
			if err != nil {
				return nil, err
			}
			access := worlds.MemberAccess{CanEdit: allowed}
			if scope != "" && member.Room.Owner != caller.ID {
				err := tx.QueryRowContext(ctx, `SELECT visit_handle FROM personal_world_memberships
					WHERE character_id=$1 AND world_id=$2 AND room_id=$3 AND visit_map=$4 AND visit_handle IS NOT NULL`,
					character, world.ID, member.Room.ID, scope).Scan(&access.VisitHandle)
				if IsMissing(err) {
					return nil, ErrForbidden
				}
				if err != nil {
					return nil, err
				}
			}
			return mutate(tx, world, member, access)
		})
	})
}

// lockMemberAccessTx is called after fencing the room, and takes the account
// before the session as in admission and account revocation.
func (r *Rooms) lockMemberAccessTx(ctx context.Context, tx *sql.Tx, member MemberRoom, caller Identity, character string) error {
	placed := r.placementOf(character)
	if caller.SessionID == "" || placed.room != member.room || placed.account != caller.ID {
		return ErrForbidden
	}
	var generation int64
	err := tx.QueryRowContext(ctx, `SELECT room_access_generation FROM accounts WHERE id = $1
		AND deletion_requested_at IS NULL AND (banned_until IS NULL OR banned_until <= clock_timestamp()) FOR SHARE`,
		caller.ID).Scan(&generation)
	if IsMissing(err) {
		return ErrForbidden
	}
	if err != nil {
		return err
	}
	if generation != placed.access.Generation {
		return ErrForbidden
	}
	return directoryError(roomdirectory.LockSessionAccessTx(ctx, tx, caller.ID, caller.SessionID))
}

// A nil replacement republishes the current revision after commit.
func (r *Rooms) updateWorld(ctx context.Context, member MemberRoom, beforeWorld func(*sql.Tx) error,
	mutate func(*sql.Tx, worlds.Snapshot) (json.RawMessage, error)) error {
	world, err := InTx(ctx, r.store, func(tx *sql.Tx) (worlds.Snapshot, error) {
		if err := r.fenceMemberRoom(ctx, tx, member); err != nil {
			return worlds.Snapshot{}, err
		}
		if beforeWorld != nil {
			if err := beforeWorld(tx); err != nil {
				return worlds.Snapshot{}, err
			}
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
	if err := offerWorldState(ctx, r.store.db, member.room, r.modes[member.Room.Mode], world); !errors.Is(err, netcode.ErrRoomClosed) {
		return err
	}
	return nil
}
