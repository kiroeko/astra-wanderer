package backend

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

var errPassageReentry = &HTTPError{
	Status: http.StatusConflict, Code: "portal_reentry_required",
	Message: "portal handoff ended; re-enter exploration from the saved position",
}

type passageReceipt struct {
	intent    admission.Passage
	grant     admission.Grant
	target    *netcode.Room
	progress  *characterProgress
	ticket    netcode.SeatReservation
	prepare   func(netcode.ActorState, []byte) ([]byte, error)
	departure *netcode.SeatDeparture
	rejected  error
	prepared  bool
	committed bool
}

// PassageRoute resolves an existing request before routing to its room host.
// Expired hosts cannot recreate their old exploration rooms or UDP tickets.
func (r *Rooms) PassageRoute(ctx context.Context, from string, caller Identity, character, portal, request string) (string, error) {
	if !ValidKey(from, 64) || !ValidKey(character, 64) || !ValidKey(portal, 64) || !ValidKey(request, 96) {
		return "", ErrInvalid
	}
	if r.directory == nil {
		return from, nil
	}
	route, err := r.directory.seats().LocatePassage(ctx, caller.ID, caller.SessionID, character, from, portal, request)
	if err != nil {
		return "", seatError(err)
	}
	if route.Target == "" {
		return from, nil
	}
	if !route.Available {
		return "", errPassageReentry
	}
	return route.Target, nil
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
// PrepareAdmission adjusts the destination admission using the final source
// actor and opaque world transfer state. It runs on the source room loop,
// so it can use live validation and must avoid I/O.
type LinkedTransfer struct {
	Mode             string
	PrepareAdmission func(actor netcode.ActorState, transfer, destination []byte) ([]byte, error)
}

func (r *Rooms) Transfer(ctx context.Context, from string, caller Identity, character, key, request string,
	plan func(MemberRoom) (LinkedTransfer, error)) (admission.Grant, error) {
	if !ValidKey(character, 64) || !ValidKey(key, 64) || !ValidKey(request, 96) || plan == nil || r.store == nil {
		return admission.Grant{}, ErrInvalid
	}
	r.admitMu.Lock()
	defer r.admitMu.Unlock()
	placed := r.placements[character]
	if placed.account == caller.ID && !roomGrantAllowsSession(placed.access.Session, caller.SessionID) {
		return admission.Grant{}, ErrForbidden
	}
	if placed.account == caller.ID && placed.passage != nil {
		past := placed.passage
		if past.intent.Request == request {
			if past.intent.Source != from || past.intent.Portal != key {
				return admission.Grant{}, ErrConflict
			}
			if past.intent.Session != caller.SessionID {
				return admission.Grant{}, ErrForbidden
			}
			return r.resolvePassage(ctx, character, past)
		}
		if !past.committed {
			return admission.Grant{}, netcode.ErrRoomBusy
		}
	}
	hostRoom, err := r.PassageRoute(ctx, from, caller, character, key, request)
	if err != nil {
		return admission.Grant{}, err
	}
	if hostRoom != from {
		return admission.Grant{}, errPassageReentry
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
	return r.beginPassage(ctx, placed, destination, caller, character, key, request, member.Actor.ID, target)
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

func (r *Rooms) beginPassage(ctx context.Context, source placement, destination roomdirectory.RoomView, caller Identity, character, key, request string,
	actor netcode.ActorID, transfer LinkedTransfer) (admission.Grant, error) {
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
	var data []byte
	if destination.Personal {
		if mode.PersonalAdmission == nil {
			return admission.Grant{}, ErrInvalid
		}
		data, err = mode.PersonalAdmission(profile, nil)
	} else {
		data, err = mode.actorData(profile)
	}
	if err != nil {
		return admission.Grant{}, err
	}
	var progress *characterProgress
	targetAdmission := netcode.Admission{Principal: character, ActorData: data, Reconnect: mode.reconnectRetention(profile),
		HideMembership: mode.HideRoomMember != nil && mode.HideRoomMember(profile)}
	if mode.Checkpoint != nil {
		targetAdmission.Checkpoint = new(netcode.ActorCheckpoint)
		progress = &characterProgress{character: profile, actor: targetAdmission.Checkpoint, capture: mode.Checkpoint,
			nextSave: time.Now().Add(checkpointInterval)}
		if destination.Personal {
			progress.worldID, progress.modeKey = destination.WorldID, mode.Key
		}
	}
	if err := r.checkModeAdmission(ctx, mode.Key); err != nil {
		return admission.Grant{}, err
	}
	release, err := r.tryRoomControl(ctx, destination.ID)
	if err != nil {
		return admission.Grant{}, err
	}
	reserved, err := target.ReserveSeats(ctx, []netcode.Admission{targetAdmission}, 0)
	release()
	if err != nil {
		return admission.Grant{}, err
	}
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	r.mu.RLock()
	destination = r.withOccupancy(destination, target)
	r.mu.RUnlock()
	grant := admission.Grant{Room: destination, Character: character,
		Ticket: base64.RawURLEncoding.EncodeToString(reserved[0].Ticket[:]), ExpiresAt: reserved[0].ExpiresAt,
		Map: slices.Clone(mode.PublicMap), AuthorityGeneration: r.recoveryGeneration(destination)}
	intent := admission.Passage{
		Account: source.account, Session: caller.SessionID, Generation: source.access.Generation,
		Character: character, Request: request, Portal: key, Source: source.room.Name(), Target: target.Name(),
		SourceEpoch: fmt.Sprintf("%016x", source.room.Epoch()), SourceActor: uint32(actor),
		TargetEpoch: fmt.Sprintf("%016x", target.Epoch()), ReservationEnd: grant.ExpiresAt.Truncate(time.Microsecond),
	}
	if destination.Personal {
		intent.WorldID = destination.WorldID
	}
	if r.directory != nil {
		intent.Authority = r.directory.seatAuthority()
	}
	passage := &passageReceipt{intent: intent, grant: grant, target: target, progress: progress, ticket: reserved[0]}
	if transfer.PrepareAdmission != nil {
		passage.prepare = func(actor netcode.ActorState, state []byte) ([]byte, error) {
			return transfer.PrepareAdmission(actor, state, data)
		}
	}
	source.passage = passage
	r.placements[character] = source
	return r.resolvePassage(work, character, passage)
}

func (r *Rooms) resolvePassage(ctx context.Context, character string, passage *passageReceipt) (admission.Grant, error) {
	if err := r.finishPassage(ctx, character, passage); err != nil {
		return admission.Grant{}, err
	}
	return passage.grant, nil
}

// Called with admitMu held. The pending target ticket is private until both
// the old actor and the durable seat have been moved. A previous uncertain SQL
// result is resolved by replaying the exact command.
func (r *Rooms) finishPassage(ctx context.Context, character string, passage *passageReceipt) error {
	if !passage.targetAvailable(time.Now()) {
		return errPassageReentry
	}
	if passage.committed {
		return nil
	}
	placed := r.placements[character]
	if passage.rejected != nil {
		return r.rejectPassage(ctx, character, placed)
	}
	if !passage.prepared {
		if r.directory != nil {
			if err := seatError(r.directory.seats().PreparePassage(ctx, passage.intent)); err != nil {
				if errors.Is(err, admission.ErrPaused) || errors.Is(err, ErrConflict) ||
					errors.Is(err, ErrForbidden) || errors.Is(err, ErrUnauthorized) {
					return errors.Join(err, r.cancelPassage(ctx, character, placed))
				}
				return err
			}
		}
		passage.prepared = true
	}
	if placed.room != passage.target {
		if !passage.targetAvailable(time.Now()) {
			return errors.Join(errPassageReentry, r.cancelPassage(ctx, character, placed))
		}
		if !r.LeaseActive() {
			return roomdirectory.ErrUnavailable
		}
		if slices.ContainsFunc(placed.room.Members(), func(member netcode.RoomMember) bool {
			return member.Principal == character && uint32(member.Actor) != passage.intent.SourceActor
		}) {
			return errors.Join(ErrConflict, r.cancelPassage(ctx, character, placed))
		}
		if passage.prepare != nil {
			if passage.departure == nil {
				departure, err := placed.room.DepartSeat(ctx, character, netcode.ActorID(passage.intent.SourceActor), passage.prepare)
				if err != nil {
					if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, netcode.ErrRoomBusy) {
						return err
					}
					if errors.Is(err, netcode.ErrRoomClosed) {
						return errPassageReentry
					}
					passage.rejected = err
					return r.rejectPassage(ctx, character, placed)
				}
				passage.departure = &departure
				if placed.room.RecoveryEnabled() {
					passage.intent.SourceCheckpointTick = uint64(departure.FirstAbsentTick)
				}
			}
			if err := passage.target.SetReservationActorData(ctx, passage.ticket.Ticket, character, passage.departure.ActorData); err != nil {
				if errors.Is(err, netcode.ErrRoomClosed) || errors.Is(err, netcode.ErrInvalidAdmission) {
					return errPassageReentry
				}
				return err
			}
		} else {
			if err := placed.room.Leave(ctx, character); err != nil && !errors.Is(err, netcode.ErrRoomClosed) {
				return err
			}
			passage.intent.SourceCheckpointTick = nextSeatCheckpointTick(placed.room)
		}
		placed.room = passage.target
		placed.access.Session = passage.intent.Session
		placed.progress = passage.progress
		r.placements[character] = placed
	}
	if r.directory != nil {
		if err := seatError(r.directory.seats().CommitPassage(ctx, passage.intent)); err != nil {
			return err
		}
	} else if intent := passage.intent; intent.WorldID != "" {
		if err := r.movePersonalPresence(ctx, intent.WorldID, intent.Source, intent.Target, character, intent.Session); err != nil {
			return err
		}
	}
	passage.committed = true
	passage.prepare = nil
	passage.departure = nil
	return nil
}

func (r *Rooms) rejectPassage(ctx context.Context, character string, placed placement) error {
	outcome := placed.passage.rejected
	if err := r.cancelPassage(ctx, character, placed); err != nil {
		return err
	}
	return outcome
}

func (p *passageReceipt) targetAvailable(now time.Time) bool {
	return now.Before(p.grant.ExpiresAt) && !p.target.Closed() && !p.target.Terminating()
}

func (r *Rooms) cancelPassage(ctx context.Context, character string, placed placement) error {
	if r.directory != nil && placed.passage.rejected != nil {
		if err := r.directory.seats().CancelPreparedPassage(ctx, placed.passage.intent); err != nil {
			return err
		}
	}
	if err := placed.passage.target.Leave(ctx, character); err != nil && !errors.Is(err, netcode.ErrRoomClosed) {
		return err
	}
	placed.passage = nil
	r.placements[character] = placed
	return nil
}
