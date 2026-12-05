package backend

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

var ErrActivityClosed = &HTTPError{Status: http.StatusConflict, Code: "activity_closed", Message: "this activity is closed to new entries"}

func (m Mode) activityOpenAt(at time.Time) bool {
	return m.ActivityOpen == nil || m.ActivityOpen(at)
}

// ActivityAlive lets the application retire its coordination records after
// the instance's local runtime or hosted authority is gone.
func (r *Rooms) ActivityAlive(ctx context.Context, room string) (bool, error) {
	_, err := r.lookup(ctx, room)
	if errors.Is(err, ErrNotFound) || errors.Is(err, directory.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (r *Rooms) LocalActivity(id string) (admission.ActivityInstance, error) {
	r.mu.RLock()
	item, found := r.items[id]
	r.mu.RUnlock()
	if !found || item.room.Closed() {
		return admission.ActivityInstance{}, ErrNotFound
	}
	if !r.LeaseActive() || !r.modes[item.definition.Mode].acceptsLinkedActivity() {
		return admission.ActivityInstance{}, ErrForbidden
	}
	return admission.ActivityInstance{EntryDeadline: item.room.EntryDeadline(), Members: r.localActorSeats(item.room)}, nil
}

// LocalActorSeats supplies read-only checkpoints for a local room. Gameplay
// still revalidates a seat through its write capability.
func (r *Rooms) LocalActorSeats(id string) []admission.ActivitySeat {
	room, found := r.localRoom(id)
	if !found || room.Closed() || !r.LeaseActive() {
		return nil
	}
	return r.localActorSeats(room)
}

func (r *Rooms) localActorSeats(room *netcode.Room) []admission.ActivitySeat {
	var seats []admission.ActivitySeat
	for _, member := range room.Members() {
		if member.State == netcode.MemberReserved {
			continue
		}
		placed := r.placementOf(member.Principal)
		if placed.room != room || placed.progress == nil {
			continue
		}
		actor, _ := placed.progress.actor.Latest()
		seats = append(seats, admission.ActivitySeat{
			Account: placed.account, Character: member.Principal, Session: placed.access.Session, Actor: actor,
			Connected: member.State == netcode.MemberConnected,
		})
	}
	return seats
}

func (r *Rooms) CloseActivity(ctx context.Context, id string) error {
	if _, err := r.LocalActivity(id); err != nil {
		return err
	}
	return r.Close(ctx, id, "", true)
}

// ConnectedAccounts reports only the players with a connected seat on this
// room's authority. The accounts are for app-side invitation selection.
func (r *Rooms) ConnectedAccounts(room string) ([]string, error) {
	instance, ok := r.localRoom(room)
	if !ok || instance.Closed() {
		return nil, ErrNotFound
	}
	holds := instance.Members()
	accounts := make([]string, 0, len(holds))
	for _, member := range holds {
		if member.State == netcode.MemberConnected {
			placed := r.placementOf(member.Principal)
			if placed.room == instance && placed.account != "" {
				accounts = append(accounts, placed.account)
			}
		}
	}
	return accounts, nil
}

// CharacterRoom locates the held seat. Gameplay must still authorize the
// caller against the mounted actor before writing any state.
func (r *Rooms) CharacterRoom(ctx context.Context, character string) (directory.RoomView, error) {
	return r.joinHeldRoom(ctx, character)
}

// ConnectedPersonalWorldAccounts snapshots connected participants across the
// ordinary maps on this world's authority.
func (r *Rooms) ConnectedPersonalWorldAccounts(world string) []string {
	r.personalMapMu.RLock()
	defer r.personalMapMu.RUnlock()
	var accounts []string
	for room := range r.personalMaps[world] {
		for _, member := range room.Members() {
			if member.State == netcode.MemberConnected {
				placed := r.placementOf(member.Principal)
				if placed.room == room && placed.account != "" {
					accounts = append(accounts, placed.account)
				}
			}
		}
	}
	return accounts
}

func (r *Rooms) PersonalMapRoom(ctx context.Context, from, target string) (directory.RoomView, error) {
	source, err := r.Get(from)
	if err != nil {
		return directory.RoomView{}, err
	}
	if !source.Personal || source.WorldID == "" {
		return directory.RoomView{}, ErrForbidden
	}
	if target == source.Mode {
		return source, nil
	}
	return r.linkedRoom(ctx, source, target)
}

// OpenLinkedActivity allocates a private activity alongside the originating
// saved map. The activity has its own unsaved state and only accepts transfers
// from that map. Its host and return map stay together for the run.
func (r *Rooms) OpenLinkedActivity(ctx context.Context, origin, owner, modeKey, request string, members int, enterUntil time.Time) (directory.RoomView, error) {
	mode, found := r.modes[modeKey]
	if !found || !mode.acceptsLinkedActivity() || !ValidKey(request, 96) || enterUntil.IsZero() {
		return directory.RoomView{}, ErrInvalid
	}
	if !time.Now().Before(enterUntil) {
		return directory.RoomView{}, ErrActivityClosed
	}
	source, err := r.Get(origin)
	if err != nil {
		return directory.RoomView{}, err
	}
	if !source.Personal || source.Owner != owner {
		return directory.RoomView{}, ErrForbidden
	}
	return r.createRoom(ctx, owner, directory.CreateRoom{Name: mode.Name, Mode: modeKey, Unlisted: true},
		request, false, origin, "", activityAllocation{seats: mode.activitySeats(members), reserveUntil: enterUntil,
			confirmedAt: enterUntil.Add(-mode.ActivityLoadTimeout)})
}

type activityAllocation struct {
	seats        int
	reserveUntil time.Time
	confirmedAt  time.Time
}

func (m Mode) acceptsLinkedActivity() bool {
	return m.PlayerEntry == ActivityPlayerRoom && !m.PersonalWorld && !m.Persistent &&
		m.Parent == "" && m.Options.EndWhenVacant
}

func (m Mode) activitySeats(members int) int {
	if m.FixedActivitySeats {
		return members
	}
	return 0
}

func (m Mode) allowsActivitySeats(request directory.CreateRoom, seats int) bool {
	if !m.FixedActivitySeats {
		return seats == 0
	}
	return request.Unlisted && !request.Personal && m.acceptsLinkedActivity() && seats > 0 && seats <= m.Options.Config.MaxPlayers
}

// LeaveActivity releases an authenticated participant's transient seat. This
// also checkpoints the character before a caller can open their own world.
func (r *Rooms) LeaveActivity(ctx context.Context, room string, caller Identity, character string) error {
	release, err := r.lockCharacterTransitions(ctx, true, character)
	if err != nil {
		return err
	}
	defer release()
	placed := r.placementOf(character)
	if placed.room == nil || placed.room.Name() != room {
		return nil
	}
	if placed.account != caller.ID ||
		!admission.AllowsSession(placed.access.Session, caller.SessionID) {
		return ErrForbidden
	}
	member, err := r.memberRoom(room, caller.ID, character)
	if err != nil {
		return err
	}
	if member.Room.Personal || r.modes[member.Room.Mode].PlayerEntry != ActivityPlayerRoom {
		return ErrForbidden
	}
	_, err = InTx(ctx, r.store, func(tx *sql.Tx) (struct{}, error) {
		_, err := r.LockPublicMemberCharacter(ctx, tx, member, caller, character)
		return struct{}{}, err
	})
	if err != nil {
		return err
	}
	err = r.leaveSeat(ctx, room, character, false)
	if errors.Is(err, netcode.ErrRoomClosed) {
		return nil
	}
	return err
}

// OpenUnlistedRoom reserves a seat in a caller-owned transient instance.
// Request keys let a repeated entry reuse the same instance while it is live.
func (r *Rooms) OpenUnlistedRoom(ctx context.Context, user Identity, character, mode string, prepared json.RawMessage) (admission.Grant, error) {
	definition := r.modes[mode]
	if len(prepared) != 0 && definition.PrepareAdmission == nil {
		return admission.Grant{}, ErrInvalid
	}
	profile, err := r.store.Character(ctx, user.ID, character)
	if err != nil {
		return admission.Grant{}, err
	}
	profile.roomAccess = roomAccessFor(user)
	profile.prepared = prepared
	key := fmt.Sprintf("resume-%x", sha256.Sum256([]byte(character+"/"+mode)))
	name := definition.Name
	if !validName(name) {
		name = mode
	}
	room, err := r.allocateRoom(ctx, user.ID, directory.CreateRoom{Name: name, Mode: mode, Unlisted: true},
		key, false, "", "", definition.activitySeats(1))
	if err != nil {
		return admission.Grant{}, err
	}
	grants, err := r.reserveHosted(ctx, room, []Character{profile}, nil)
	if err != nil {
		return admission.Grant{}, err
	}
	return grants[0], nil
}
