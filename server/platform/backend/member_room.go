package backend

import (
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type passageReceipt struct {
	from, key, request string
	grant              admission.Grant
	committed          bool
}

// MemberRoom identifies an authenticated local seat and, when available,
// its last completed authoritative actor checkpoint.
type MemberRoom struct {
	Room     roomdirectory.RoomView
	Actor    netcode.ActorState
	HasActor bool
	room     *netcode.Room
}

// Called with admitMu held.
func (r *Rooms) connectedPlacement(room, account, character string) (placement, error) {
	placed := r.placements[character]
	if placed.room == nil || placed.room.Name() != room || placed.account != account {
		return placement{}, ErrForbidden
	}
	if !r.LeaseActive() {
		return placement{}, roomdirectory.ErrUnavailable
	}
	if !slices.ContainsFunc(placed.room.Members(), func(member netcode.RoomMember) bool {
		return member.Principal == character && member.State == netcode.MemberConnected
	}) {
		return placement{}, ErrForbidden
	}
	return placed, nil
}

func (r *Rooms) memberRoom(room, account, character string) (MemberRoom, error) {
	placed, err := r.connectedPlacement(room, account, character)
	if err != nil {
		return MemberRoom{}, err
	}
	view, err := r.Get(room)
	if err != nil {
		return MemberRoom{}, err
	}
	member := MemberRoom{Room: view, room: placed.room}
	if placed.progress != nil {
		member.Actor, member.HasActor = placed.progress.actor.Latest()
	}
	return member, nil
}

// WithMember serializes an authenticated operation with local seat transitions.
// The callback must not call another method that takes the admission lock.
func (r *Rooms) WithMember(room, account, character string, run func(MemberRoom) error) error {
	if run == nil {
		return ErrInvalid
	}
	r.admitMu.Lock()
	defer r.admitMu.Unlock()
	member, err := r.memberRoom(room, account, character)
	if err != nil {
		return err
	}
	return run(member)
}

func (r *Rooms) LocalRoomActive(id string) bool {
	room, ok := r.localRoom(id)
	return ok && !room.Closed()
}

// LinkedTransfer selects a registered child mode or the current room's parent.
// PrepareAdmission adjusts destination actor data after the source checkpoint.
type LinkedTransfer struct {
	Mode             string
	PrepareAdmission func([]byte) ([]byte, error)
}

func (r *Rooms) Transfer(ctx context.Context, from string, caller Identity, character, key, request string,
	plan func(MemberRoom) (LinkedTransfer, error)) (admission.Grant, error) {
	if !ValidKey(character, 64) || !ValidKey(key, 64) || !ValidKey(request, 96) || plan == nil || r.store == nil {
		return admission.Grant{}, ErrInvalid
	}
	r.admitMu.Lock()
	defer r.admitMu.Unlock()
	placed := r.placements[character]
	if placed.account == caller.ID && !roomGrantAllowsSession(placed.access.session, caller.SessionID) {
		return admission.Grant{}, ErrForbidden
	}
	if placed.account == caller.ID && placed.passage != nil && placed.passage.request == request {
		past := placed.passage
		if past.from != from || past.key != key || time.Now().After(past.grant.ExpiresAt) {
			return admission.Grant{}, ErrConflict
		}
		return past.grant, r.finishPassage(ctx, character, past)
	}
	member, err := r.memberRoom(from, caller.ID, character)
	if err != nil {
		return admission.Grant{}, err
	}
	target, err := plan(member)
	if err != nil {
		return admission.Grant{}, err
	}
	if r.Draining() {
		return admission.Grant{}, netcode.ErrRoomLocked
	}
	if err := r.checkModeAdmission(ctx, target.Mode); err != nil {
		return admission.Grant{}, err
	}
	destination, err := r.linkedRoom(ctx, member.Room, target.Mode)
	if err != nil {
		return admission.Grant{}, err
	}
	return r.beginPassage(ctx, placed, destination, character, key, request, target.PrepareAdmission)
}

func (r *Rooms) linkedRoom(ctx context.Context, source roomdirectory.RoomView, modeKey string) (roomdirectory.RoomView, error) {
	if source.ParentRoom != "" {
		parent, err := r.Get(source.ParentRoom)
		if err == nil && parent.Mode != modeKey {
			return roomdirectory.RoomView{}, ErrConflict
		}
		return parent, err
	}
	mode, found := r.modes[modeKey]
	if !found || mode.Parent != source.Mode {
		return roomdirectory.RoomView{}, ErrInvalid
	}
	return r.createRoom(ctx, source.Owner, roomdirectory.CreateRoom{Name: mode.Name, Mode: mode.Key, Unlisted: true}, "", false, source.ID, "")
}

func (r *Rooms) beginPassage(ctx context.Context, source placement, destination roomdirectory.RoomView, character, key, request string,
	prepare func([]byte) ([]byte, error)) (admission.Grant, error) {
	target, found := r.localRoom(destination.ID)
	if !found {
		return admission.Grant{}, ErrNotFound
	}
	if source.progress != nil {
		if err := r.checkpoint(ctx, source); err != nil {
			return admission.Grant{}, err
		}
	}
	profile, err := r.store.Character(ctx, source.account, character)
	if err != nil {
		return admission.Grant{}, err
	}
	mode := r.modes[destination.Mode]
	data, err := mode.actorData(profile)
	if err != nil {
		return admission.Grant{}, err
	}
	if prepare != nil {
		data, err = prepare(data)
		if err != nil {
			return admission.Grant{}, err
		}
	}
	var progress *characterProgress
	targetAdmission := netcode.Admission{Principal: character, ActorData: data,
		HideMembership: mode.HideRoomMember != nil && mode.HideRoomMember(profile)}
	if mode.Checkpoint != nil {
		targetAdmission.Checkpoint = new(netcode.ActorCheckpoint)
		progress = &characterProgress{character: profile, actor: targetAdmission.Checkpoint, capture: mode.Checkpoint,
			nextSave: time.Now().Add(checkpointInterval)}
	}
	if err := r.checkModeAdmission(ctx, mode.Key); err != nil {
		return admission.Grant{}, err
	}
	reserved, err := target.ReserveSeats(ctx, []netcode.Admission{targetAdmission}, 0)
	if err != nil {
		return admission.Grant{}, err
	}
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := source.room.Leave(work, character); err != nil {
		return admission.Grant{}, errors.Join(err, target.Leave(work, character))
	}
	r.mu.RLock()
	destination = r.withOccupancy(destination, target)
	r.mu.RUnlock()
	grant := admission.Grant{Room: destination, Character: character,
		Ticket: base64.RawURLEncoding.EncodeToString(reserved[0].Ticket[:]), ExpiresAt: reserved[0].ExpiresAt,
		Map: slices.Clone(mode.PublicMap), AuthorityGeneration: r.recoveryGeneration(mode)}
	passage := &passageReceipt{from: source.room.Name(), key: key, request: request, grant: grant}
	r.placements[character] = placement{room: target, account: source.account, access: source.access, passage: passage,
		progress: progress}
	return grant, r.finishPassage(work, character, passage)
}

func (r *Rooms) finishPassage(ctx context.Context, character string, passage *passageReceipt) error {
	if passage.committed {
		return nil
	}
	if r.directory != nil {
		if err := r.directory.moveSeat(ctx, character, passage.from, passage.grant.Room.ID); err != nil {
			return err
		}
	}
	passage.committed = true
	return nil
}

func (d *roomDirectory) moveSeat(ctx context.Context, character, from, to string) error {
	result, err := d.store.db.ExecContext(ctx, `UPDATE hosted_seats s SET room_id = dest.id
		FROM hosted_rooms src
		JOIN hosted_rooms dest ON dest.id = $1 AND dest.host_id = src.host_id
		JOIN room_hosts h ON h.id = src.host_id
		WHERE src.id = s.room_id AND s.character_id = $2 AND src.id = $3 AND h.id = $4 AND h.incarnation = $5
		AND h.lease_until > clock_timestamp()`, to, character, from, d.node.ID, d.incarnation)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil || changed == 1 {
		return err
	}
	// A previous UPDATE may have committed while its response was interrupted.
	held, err := d.hasSeat(ctx, to, character)
	if err != nil {
		return err
	}
	if !held {
		return ErrConflict
	}
	return nil
}
