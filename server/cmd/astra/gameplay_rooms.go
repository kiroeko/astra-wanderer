//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

type gameplayRooms struct {
	*backend.Rooms
	syncFormation func(context.Context, string, string) error
}

func observeMember(member backend.MemberRoom) game.RoomObservation {
	return game.RoomObservation{
		ID: member.Room.ID, Mode: member.Room.Mode, WorldID: member.Room.WorldID, Owner: member.Room.Owner, Personal: member.Room.Personal,
		Actor: member.Actor, HasActor: member.HasActor,
	}
}

type gameplaySeat struct {
	backend.MemberRoom
	rooms     *backend.Rooms
	caller    identity.Identity
	character string
}

func (s gameplaySeat) Observation() game.RoomObservation { return observeMember(s.MemberRoom) }

func (s gameplaySeat) CheckPersonal(ctx context.Context) error {
	return s.rooms.CheckPersonalMember(ctx, s.MemberRoom, s.caller, s.character)
}

func (s gameplaySeat) LockCharacter(ctx context.Context, tx *sql.Tx) (characters.Profile, error) {
	if s.MemberRoom.Room.Personal {
		locked, err := s.rooms.LockPersonalMemberCharacter(ctx, tx, s.MemberRoom, s.caller, s.character)
		return locked.Profile, err
	}
	locked, err := s.rooms.LockPublicMemberCharacter(ctx, tx, s.MemberRoom, s.caller, s.character)
	return locked.Profile, err
}

func (r gameplayRooms) WithMember(room string, caller identity.Identity, character string, run func(game.ExplorationSeat) error) error {
	return r.Rooms.WithMember(room, caller.ID, character, func(member backend.MemberRoom) error {
		return run(gameplaySeat{MemberRoom: member, rooms: r.Rooms, caller: caller, character: character})
	})
}

func (r gameplayRooms) WithMemberTransition(ctx context.Context, room string, caller identity.Identity, character string, run func(game.ExplorationSeat) error) error {
	return r.Rooms.WithMemberTransition(ctx, room, caller.ID, character, func(member backend.MemberRoom) error {
		return run(gameplaySeat{MemberRoom: member, rooms: r.Rooms, caller: caller, character: character})
	})
}

func (r gameplayRooms) UpdateEditableMemberWorld(ctx context.Context, room string, caller identity.Identity, character string,
	mutate func(*sql.Tx, worlds.Snapshot, game.RoomObservation) (json.RawMessage, error)) error {
	return r.Rooms.UpdateEditableMemberWorld(ctx, room, caller, character,
		func(tx *sql.Tx, saved worlds.Snapshot, member backend.MemberRoom) (json.RawMessage, error) {
			return mutate(tx, saved, observeMember(member))
		})
}

func (r gameplayRooms) UpdatePersonalMemberWorld(ctx context.Context, room string, caller identity.Identity, character string,
	mutate func(*sql.Tx, worlds.Snapshot, game.RoomObservation, worlds.MemberAccess) (json.RawMessage, error)) error {
	return r.Rooms.UpdatePersonalMemberWorld(ctx, room, caller, character,
		func(tx *sql.Tx, saved worlds.Snapshot, member backend.MemberRoom, access worlds.MemberAccess) (json.RawMessage, error) {
			return mutate(tx, saved, observeMember(member), access)
		})
}

func (r gameplayRooms) TransferLinkedActivity(ctx context.Context, from, to string, caller identity.Identity,
	character, key, request string, plan func(game.RoomObservation) (admission.LinkedTransfer, error)) (admission.Grant, error) {
	return r.Rooms.TransferLinkedActivity(ctx, from, to, caller, character, key, request,
		r.planTransfer(ctx, caller.ID, plan))
}

func (r gameplayRooms) Transfer(ctx context.Context, from string, caller identity.Identity, character, key, request string,
	plan func(game.RoomObservation) (admission.LinkedTransfer, error)) (admission.Grant, error) {
	return r.Rooms.Transfer(ctx, from, caller, character, key, request,
		r.planTransfer(ctx, caller.ID, plan))
}

func (r gameplayRooms) planTransfer(ctx context.Context, account string, plan func(game.RoomObservation) (admission.LinkedTransfer, error)) func(backend.MemberRoom) (admission.LinkedTransfer, error) {
	return func(member backend.MemberRoom) (admission.LinkedTransfer, error) {
		if err := r.syncFormation(ctx, member.Room.ID, account); err != nil {
			return admission.LinkedTransfer{}, err
		}
		return plan(observeMember(member))
	}
}
