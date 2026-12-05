package backend

import (
	"context"
	"database/sql"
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
	intent     admission.Passage
	sourceSeat netcode.ActorID
	grant      admission.Grant
	target     *netcode.Room
	progress   *characterProgress
	ticket     netcode.SeatReservation
	prepare    func(netcode.ActorState, []byte) ([]byte, error)
	departure  *netcode.SeatDeparture
	rejected   error
	prepared   bool
	committed  bool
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
	seat     netcode.RoomMember
}

// HasAccountSeat includes held reservations and reconnect windows. A change to
// an account's admission data can use the same transaction that locked it.
func (r *Rooms) HasAccountSeat(ctx context.Context, tx *sql.Tx, account string) (bool, error) {
	return r.hasAccountSeat(ctx, tx, account, nil, "")
}

// HasAccountSeatInModes limits the reservation check to selected gameplay modes.
func (r *Rooms) HasAccountSeatInModes(ctx context.Context, tx *sql.Tx, account string, modes []string, exceptRoom string) (bool, error) {
	if len(modes) == 0 {
		return false, nil
	}
	return r.hasAccountSeat(ctx, tx, account, modes, exceptRoom)
}

func (r *Rooms) hasAccountSeat(ctx context.Context, tx *sql.Tx, account string, modes []string, exceptRoom string) (bool, error) {
	if r.directory != nil {
		var held bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM characters c JOIN hosted_seats s ON s.character_id=c.id
			JOIN hosted_rooms r ON r.id=s.room_id JOIN room_hosts h ON h.id=r.host_id
			WHERE c.account_id=$1 AND h.lease_until>statement_timestamp()
				AND ($2 OR r.mode_key=ANY($3::varchar[])) AND r.id<>$4)`, account, modes == nil, modes, exceptRoom).Scan(&held)
		return held, err
	}
	for _, placed := range r.placementSnapshot() {
		if placed.account != account || placed.room == nil || placed.room.Name() == exceptRoom {
			continue
		}
		if modes == nil {
			return true, nil
		}
		r.mu.RLock()
		item, found := r.items[placed.room.Name()]
		r.mu.RUnlock()
		if found && !placed.room.Closed() && slices.Contains(modes, item.definition.Mode) {
			return true, nil
		}
	}
	return false, nil
}

// Read the locally indexed placement and the last completed room checkpoint.
func (r *Rooms) memberRoom(room, account, character string) (MemberRoom, error) {
	placed := r.placementOf(character)
	if placed.room == nil || placed.room.Name() != room || placed.account != account {
		return MemberRoom{}, ErrForbidden
	}
	if !r.LeaseActive() {
		return MemberRoom{}, roomdirectory.ErrUnavailable
	}
	members := placed.room.Members()
	index := slices.IndexFunc(members, func(member netcode.RoomMember) bool {
		return member.Principal == character && member.State == netcode.MemberConnected
	})
	if index < 0 {
		return MemberRoom{}, ErrForbidden
	}
	view, err := r.Get(room)
	if err != nil {
		return MemberRoom{}, err
	}
	member := MemberRoom{Room: view, room: placed.room, seat: members[index]}
	if placed.progress != nil {
		member.Actor, member.HasActor = placed.progress.actor.Latest()
		member.HasActor = member.HasActor && (member.Actor.ID == member.seat.Actor || member.Actor.ControlledBy == member.seat.Actor)
	}
	return member, nil
}

// WithMember supplies an authenticated seat snapshot. Durable actions fence the room and seat in their transaction.
func (r *Rooms) WithMember(room, account, character string, run func(MemberRoom) error) error {
	if run == nil {
		return ErrInvalid
	}
	member, err := r.memberRoom(room, account, character)
	if err != nil {
		return err
	}
	return run(member)
}

// WithMemberTransition serializes a room action that persists and publishes
// actor state with local seat moves and device handoff. The action still fences
// the authenticated seat in its write transaction.
func (r *Rooms) WithMemberTransition(ctx context.Context, room, account, character string, run func(MemberRoom) error) error {
	release, err := r.lockCharacterTransitions(ctx, true, character)
	if err != nil {
		return err
	}
	defer release()
	if pending := r.placementOf(character).passage; pending != nil && !pending.committed {
		return netcode.ErrRoomBusy
	}
	return r.WithMember(room, account, character, run)
}

func (m MemberRoom) checkSeat() error {
	if m.seat.Principal != "" && !slices.Contains(m.room.Members(), m.seat) {
		return ErrForbidden
	}
	return nil
}

// fenceMemberRoom locks the room's directory row across the write. Taking over
// or retiring this room must update or delete that row. Lease renewal and work
// in unrelated rooms can continue while the transaction waits for its assets.
func (r *Rooms) fenceMemberRoom(ctx context.Context, tx *sql.Tx, member MemberRoom) error {
	if !r.LeaseActive() {
		return roomdirectory.ErrUnavailable
	}
	if host := r.directory; host != nil {
		var id string
		err := tx.QueryRowContext(ctx, `SELECT r.id FROM hosted_rooms r JOIN room_hosts h ON h.id = r.host_id
			WHERE r.id = $1 AND r.world_id IS NOT DISTINCT FROM NULLIF($2, '') AND r.mode_key = $3 AND r.recovery_ready
			AND h.id = $4 AND h.incarnation = $5 AND h.lease_until > clock_timestamp() FOR SHARE OF r`,
			member.Room.ID, member.Room.WorldID, member.Room.Mode, host.node.ID, host.incarnation).Scan(&id)
		if IsMissing(err) {
			return roomdirectory.ErrUnavailable
		}
		return err
	}
	view, err := r.Get(member.Room.ID)
	if err != nil || view.WorldID != member.Room.WorldID || view.Mode != member.Room.Mode || view.Personal != member.Room.Personal {
		return roomdirectory.ErrUnavailable
	}
	return nil
}

// LockPublicMemberCharacter fences the room, account and live login before
// locking the character and its seat for a public-room gameplay transaction.
func (r *Rooms) LockPublicMemberCharacter(ctx context.Context, tx *sql.Tx, member MemberRoom, caller Identity, character string) (Character, error) {
	if member.Room.Personal || member.seat.Principal != character || character == "" || caller.ID == "" {
		return Character{}, ErrForbidden
	}
	if err := r.fenceMemberRoom(ctx, tx, member); err != nil {
		return Character{}, err
	}
	if err := r.lockMemberAccessTx(ctx, tx, member, caller, character); err != nil {
		return Character{}, err
	}
	return r.lockPublicMemberCharacterTx(ctx, tx, member, caller, character)
}

// The caller has fenced the room and locked the active account and login.
func (r *Rooms) lockPublicMemberCharacterTx(ctx context.Context, tx *sql.Tx, member MemberRoom, caller Identity, character string) (Character, error) {
	profile, err := LockCharacterInTx(ctx, tx, caller.ID, character)
	if err != nil {
		return Character{}, err
	}
	if r.directory != nil {
		var principal string
		err := tx.QueryRowContext(ctx, `SELECT s.character_id FROM hosted_seats s JOIN accounts a ON a.id = $3
			WHERE s.character_id = $1 AND s.room_id = $2 AND s.access_generation = a.room_access_generation
			AND a.deletion_requested_at IS NULL AND (a.banned_until IS NULL OR a.banned_until <= clock_timestamp())
			AND (s.access_session_id IS NULL OR s.access_session_id = $4) FOR SHARE OF s`,
			character, member.Room.ID, caller.ID, caller.SessionID).Scan(&principal)
		if IsMissing(err) {
			return Character{}, ErrForbidden
		}
		if err != nil {
			return Character{}, err
		}
	}
	return profile, member.checkSeat()
}

func (r *Rooms) LocalRoomActive(id string) bool {
	room, ok := r.localRoom(id)
	return ok && !room.Closed()
}

// LinkedTransfer selects a registered child, the current room's parent, or a
// sibling map within the same saved world.
// PrepareAdmission adjusts the destination admission using the final source
// actor and opaque world transfer state. It runs on the source room loop,
// so it can use live validation and must avoid I/O.
type LinkedTransfer = admission.LinkedTransfer

func (r *Rooms) Transfer(ctx context.Context, from string, caller Identity, character, key, request string,
	plan func(MemberRoom) (LinkedTransfer, error)) (admission.Grant, error) {
	return r.transfer(ctx, from, "", caller, character, key, request, plan)
}

// TransferLinkedActivity crosses the boundary of an explicitly created
// activity. The caller validates participation before preparing a transfer.
func (r *Rooms) TransferLinkedActivity(ctx context.Context, from, to string, caller Identity, character, key, request string,
	plan func(MemberRoom) (LinkedTransfer, error)) (admission.Grant, error) {
	if !ValidKey(to, 64) {
		return admission.Grant{}, ErrInvalid
	}
	return r.transfer(ctx, from, to, caller, character, key, request, plan)
}

func (r *Rooms) transfer(ctx context.Context, from, to string, caller Identity, character, key, request string,
	plan func(MemberRoom) (LinkedTransfer, error)) (admission.Grant, error) {
	if !ValidKey(character, 64) || !ValidKey(key, 64) || !ValidKey(request, 96) || plan == nil || r.store == nil {
		return admission.Grant{}, ErrInvalid
	}
	release, err := r.lockCharacterTransitions(ctx, true, character)
	if err != nil {
		return admission.Grant{}, err
	}
	defer release()
	placed := r.placementOf(character)
	if placed.account == caller.ID && !admission.AllowsSession(placed.access.Session, caller.SessionID) {
		changed, err := r.applyDeviceReplacement(ctx, character, placed)
		if err != nil {
			return admission.Grant{}, err
		}
		if !changed {
			return admission.Grant{}, ErrForbidden
		}
		placed = r.placementOf(character)
		if placed.access.Session != caller.SessionID {
			return admission.Grant{}, ErrForbidden
		}
	}
	if placed.account == caller.ID && placed.passage != nil {
		past := placed.passage
		if past.intent.Request == request {
			if past.intent.Source != from || past.intent.Portal != key ||
				to != "" && past.intent.Target != to {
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
	if to != "" {
		destination, err := r.linkedActivityDestination(ctx, member.Room, to, target.Mode, caller, character)
		if err != nil {
			return admission.Grant{}, err
		}
		return r.beginPassage(ctx, placed, destination, caller, character, key, request, member, target, true)
	}
	if caller.ID != member.Room.Owner && r.modes[member.Room.Mode].visitScope() != r.modes[target.Mode].visitScope() {
		return admission.Grant{}, ErrForbidden
	}
	if member.Room.Personal && caller.ID != member.Room.Owner && (r.modes[member.Room.Mode].RequireOnlineOwnerForVisitors ||
		r.modes[target.Mode].RequireOnlineOwnerForVisitors) {
		if err := admission.RequireOwnerForContinuingVisit(ctx, r.store.db, member.Room.WorldID, member.Room.Owner); err != nil {
			return admission.Grant{}, err
		}
	}
	destination, err := r.linkedRoom(ctx, member.Room, target.Mode)
	if err != nil {
		return admission.Grant{}, err
	}
	return r.beginPassage(ctx, placed, destination, caller, character, key, request, member, target, false)
}

func (r *Rooms) linkedActivityDestination(ctx context.Context, source roomdirectory.RoomView, to, mode string, caller Identity, character string) (roomdirectory.RoomView, error) {
	target, err := r.Get(to)
	if err != nil {
		return roomdirectory.RoomView{}, err
	}
	saved, activity := source, target
	if target.Personal {
		saved, activity = target, source
	}
	if target.Mode != mode || !saved.Personal || saved.WorldID == "" || activity.Personal ||
		activity.WorldID != "" || !activity.Unlisted || activity.ParentRoom == "" ||
		saved.Owner != activity.Owner || !r.modes[activity.Mode].acceptsLinkedActivity() {
		return roomdirectory.RoomView{}, ErrForbidden
	}
	if activity.ParentRoom != saved.ID {
		if !target.Personal {
			return roomdirectory.RoomView{}, ErrForbidden
		}
		entrance, err := r.Get(activity.ParentRoom)
		if err != nil {
			return roomdirectory.RoomView{}, err
		}
		if !entrance.Personal || entrance.WorldID != saved.WorldID || entrance.Owner != saved.Owner {
			return roomdirectory.RoomView{}, ErrForbidden
		}
	}
	if caller.ID != saved.Owner {
		if err := admission.RequireOwnerForContinuingVisit(ctx, r.store.db, saved.WorldID, saved.Owner); err != nil {
			return roomdirectory.RoomView{}, err
		}
	}
	var eligible bool
	err = r.store.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM authorized_personal_world_memberships
		WHERE character_id=$1 AND world_id=$2 AND room_id=$3 AND session_id=$4)`,
		character, saved.WorldID, source.ID, caller.SessionID).Scan(&eligible)
	if err == nil && !eligible {
		err = ErrForbidden
	}
	return target, err
}

func (r *Rooms) linkedRoom(ctx context.Context, source roomdirectory.RoomView, modeKey string) (roomdirectory.RoomView, error) {
	if source.Mode == modeKey {
		return roomdirectory.RoomView{}, ErrInvalid
	}
	if source.ParentRoom != "" {
		parent, err := r.Get(source.ParentRoom)
		if err != nil || parent.Mode == modeKey {
			return parent, err
		}
		if !source.Personal || !parent.Personal || parent.WorldID != source.WorldID {
			return roomdirectory.RoomView{}, ErrConflict
		}
		source = parent
	}
	mode, found := r.modes[modeKey]
	if !found || mode.Parent != source.Mode {
		return roomdirectory.RoomView{}, ErrInvalid
	}
	request := roomdirectory.CreateRoom{Name: mode.Name, Mode: mode.Key, Unlisted: true}
	if r.directory == nil || source.Node.ID == r.node.ID {
		return r.createRoom(ctx, source.Owner, request, "", false, source.ID, "", activityAllocation{})
	}
	room, err := r.directory.createOnHost(ctx, source.Node, remoteRoomAllocation{Owner: source.Owner, Request: request,
		Parent: source.ID, ModeFingerprint: r.roomModeFingerprint(modeKey)})
	if err == nil && (room.ParentRoom != source.ID || room.WorldID != source.WorldID || room.Node.ID != source.Node.ID ||
		room.Mode != modeKey || room.Personal != source.Personal || room.Owner != source.Owner) {
		return roomdirectory.RoomView{}, roomdirectory.ErrUnavailable
	}
	return room, err
}

func (r *Rooms) beginPassage(ctx context.Context, source placement, destination roomdirectory.RoomView, caller Identity, character, key, request string,
	member MemberRoom, transfer LinkedTransfer, linkedActivity bool) (admission.Grant, error) {
	target, found := r.localRoom(destination.ID)
	if !found {
		return admission.Grant{}, ErrNotFound
	}
	if source.progress != nil {
		if err := r.checkpoint(ctx, source, false); err != nil {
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
	if err == nil && mode.PrepareAdmission != nil {
		data, err = mode.PrepareAdmission(ctx, destination, profile, data, "", nil)
	}
	if err != nil {
		return admission.Grant{}, err
	}
	var progress *characterProgress
	targetAdmission := netcode.Admission{Principal: character, ActorData: data, Reconnect: mode.reconnectRetention(profile),
		HideMembership: mode.HideRoomMember != nil && mode.HideRoomMember(profile)}
	if mode.Checkpoint != nil || mode.SaveActor != nil {
		targetAdmission.Checkpoint = new(netcode.ActorCheckpoint)
		progress = &characterProgress{character: profile, actor: targetAdmission.Checkpoint, capture: mode.Checkpoint,
			save: mode.SaveActor, view: destination}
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
		SourceEpoch: fmt.Sprintf("%016x", source.room.Epoch()), SourceActor: uint32(member.Actor.ID),
		TargetEpoch: fmt.Sprintf("%016x", target.Epoch()), ReservationEnd: grant.ExpiresAt.Truncate(time.Microsecond),
		LinkedActivity: linkedActivity,
	}
	if destination.Personal {
		intent.WorldID = destination.WorldID
	} else if linkedActivity {
		intent.WorldID = member.Room.WorldID
	}
	if r.directory != nil {
		intent.Authority = r.directory.seatAuthority()
	}
	passage := &passageReceipt{intent: intent, sourceSeat: member.seat.Actor, grant: grant, target: target, progress: progress, ticket: reserved[0]}
	if transfer.PrepareAdmission != nil {
		passage.prepare = func(actor netcode.ActorState, state []byte) ([]byte, error) {
			return transfer.PrepareAdmission(actor, state, data)
		}
	}
	source.passage = passage
	r.setPlacement(character, source)
	return r.resolvePassage(work, character, passage)
}

func (r *Rooms) resolvePassage(ctx context.Context, character string, passage *passageReceipt) (admission.Grant, error) {
	if err := r.finishPassage(ctx, character, passage); err != nil {
		return admission.Grant{}, err
	}
	return passage.grant, nil
}

// Called under the character's transition guard. The pending target ticket is private until both
// the old actor and the durable seat have been moved. A previous uncertain SQL
// result is resolved by replaying the exact command.
func (r *Rooms) finishPassage(ctx context.Context, character string, passage *passageReceipt) error {
	if !passage.targetAvailable(time.Now()) {
		return errPassageReentry
	}
	if passage.committed {
		return nil
	}
	placed := r.placementOf(character)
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
			return member.Principal == character && member.Actor != passage.sourceSeat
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
		if !passage.intent.DeviceRebound {
			placed.access.Session = passage.intent.Session
		}
		placed.progress = passage.progress
		if passage.intent.LinkedActivity {
			placed.visitSuspended = !passage.grant.Room.Personal
		}
		r.setPlacement(character, placed)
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
	r.setPlacement(character, placed)
	return nil
}
