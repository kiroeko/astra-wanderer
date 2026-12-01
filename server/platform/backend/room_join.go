package backend

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

const (
	roomJoinClaimTTL       = 15 * time.Second
	roomJoinRequestTimeout = 6 * time.Second
)

type JoinRoomFilter = roomdirectory.JoinRoomFilter

func (r *Rooms) joinMode(character Character, filter JoinRoomFilter) (Mode, error) {
	mode, found := r.modes[filter.Mode]
	if !found || !mode.validLabels(filter.Labels) || filter.Region != "" && !ValidKey(filter.Region, 24) ||
		!ValidKey(character.ID, 64) || !ValidKey(character.AccountID, 64) {
		return Mode{}, ErrInvalid
	}
	return mode, nil
}

// JoinExisting reserves a seat in a matching public room without allocating a room.
func (r *Rooms) JoinExisting(ctx context.Context, character Character, filter JoinRoomFilter) (_ admission.Grant, err error) {
	started := time.Now()
	defer func() { r.directoryMetrics.observeJoin(false, started, err) }()
	mode, err := r.joinMode(character, filter)
	if err != nil {
		return admission.Grant{}, err
	}
	if mode.Parent != "" {
		return admission.Grant{}, ErrNotFound
	}
	filter.Labels = maps.Clone(filter.Labels)
	ctx, cancel := context.WithTimeout(ctx, roomJoinRequestTimeout)
	defer cancel()
	grant, _, err := r.reserveMatchingRoom(ctx, character, filter)
	return grant, err
}

// JoinOrCreate reserves one seat for a verified character. When no matching
// public room accepts the character, it creates one using the same labels.
func (r *Rooms) JoinOrCreate(ctx context.Context, character Character, filter JoinRoomFilter, name string) (_ admission.Grant, err error) {
	started := time.Now()
	defer func() { r.directoryMetrics.observeJoin(true, started, err) }()
	mode, err := r.joinMode(character, filter)
	if err != nil {
		return admission.Grant{}, err
	}
	if mode.Persistent || mode.Parent != "" {
		return admission.Grant{}, ErrForbidden
	}
	if name = strings.TrimSpace(name); name == "" {
		name = mode.Name
		if !validName(name) {
			name = mode.Key
		}
	}
	if !validName(name) {
		return admission.Grant{}, ErrInvalid
	}
	filter.Labels = maps.Clone(filter.Labels)
	if r.directory == nil {
		r.joinMu.Lock()
		defer r.joinMu.Unlock()
		return r.joinOrCreate(ctx, character, filter, name, "", "")
	}
	ctx, cancel := context.WithTimeout(ctx, roomJoinRequestTimeout)
	defer cancel()
	key, token := filter.Key(), rand.Text()
	return r.directory.withJoinClaim(ctx, key, token, func() (admission.Grant, error) {
		return r.joinOrCreate(ctx, character, filter, name, key, token)
	})
}

func (r *Rooms) joinOrCreate(ctx context.Context, character Character, filter JoinRoomFilter, name, key, token string) (admission.Grant, error) {
	grant, noCandidate, err := r.reserveMatchingRoom(ctx, character, filter)
	if !noCandidate {
		return grant, err
	}
	room, err := r.allocateRoom(ctx, character.AccountID, roomdirectory.CreateRoom{Name: name, Mode: filter.Mode, Labels: filter.Labels}, token, false, key, filter.Region, 0)
	if err != nil {
		return admission.Grant{}, err
	}
	return r.reserveJoinRoom(ctx, room, character, filter)
}

func (r *Rooms) reserveJoinRoom(ctx context.Context, room roomdirectory.RoomView, character Character, filter JoinRoomFilter) (admission.Grant, error) {
	grants, err := r.reserveHosted(ctx, room, []Character{character}, &filter)
	if err != nil {
		return admission.Grant{}, err
	}
	return grants[0], nil
}

// noCandidate permits allocation only after a definitive empty discovery.
// A failed attempt to replay a known seat keeps its original result.
func (r *Rooms) reserveMatchingRoom(ctx context.Context, character Character, filter JoinRoomFilter) (grant admission.Grant, noCandidate bool, err error) {
	if err := ctx.Err(); err != nil {
		return admission.Grant{}, false, err
	}
	started := time.Now()
	held, err := r.joinHeldRoom(ctx, character.ID)
	r.directoryMetrics.observePhase(heldSeatLookupPhase, started, err)
	if err == nil {
		if !filter.Matches(held) {
			return admission.Grant{}, false, ErrConflict
		}
		grant, err := r.reserveJoinRoom(ctx, held, character, filter)
		return grant, false, err
	}
	if !errors.Is(err, ErrNotFound) {
		return admission.Grant{}, false, err
	}
	if err := r.checkModeAdmission(ctx, filter.Mode); err != nil {
		return admission.Grant{}, false, err
	}
	grant, err = r.reserveJoinCandidate(ctx, character, filter)
	return grant, errors.Is(err, ErrNotFound), err
}

func (r *Rooms) reserveJoinCandidate(ctx context.Context, character Character, filter JoinRoomFilter) (admission.Grant, error) {
	probes := 0
	defer func() { r.directoryMetrics.observeProbes(probes) }()
	if r.directory == nil {
		probes++
		started := time.Now()
		grant, err := r.reserveLocalJoinCandidate(ctx, character, filter)
		r.directoryMetrics.observePhase(localCandidatePhase, started, err)
		return grant, err
	}
	queryStarted := time.Now()
	hosts, err := r.directory.projection().JoinCandidateHosts(ctx, r.directory.node.ID, filter.Mode,
		r.directory.modeFingerprints[filter.Mode], filter.Labels, filter.Region, r.modes[filter.Mode].PreferFilledRooms)
	r.directoryMetrics.observePhase(candidateQueryPhase, queryStarted, err)
	if err != nil {
		return admission.Grant{}, err
	}
	for _, host := range hosts {
		if err := ctx.Err(); err != nil {
			return admission.Grant{}, err
		}
		probes++
		probeStarted := time.Now()
		var grant admission.Grant
		if host.ID == r.node.ID {
			grant, err = r.reserveLocalJoinCandidate(ctx, character, filter)
			r.directoryMetrics.observePhase(localCandidatePhase, probeStarted, err)
		} else {
			grant, err = r.directory.reserveJoinOnHost(ctx, host, character, filter)
			r.directoryMetrics.observePhase(remoteCandidatePhase, probeStarted, err)
		}
		if !errors.Is(err, ErrNotFound) && !errors.Is(err, errIncompatibleRoomCandidate) {
			// A remote call may have issued a ticket before its response
			// was lost. Advance only after a definitive no-seat response.
			return grant, err
		}
	}
	return admission.Grant{}, ErrNotFound
}

func (r *Rooms) reserveLocalJoinCandidate(ctx context.Context, character Character, filter JoinRoomFilter) (admission.Grant, error) {
	type candidate struct {
		id        string
		heldSeats int
	}
	preferFilled := r.modes[filter.Mode].PreferFilledRooms
	r.mu.RLock()
	now := time.Now()
	candidates := make([]candidate, 0)
	if !r.draining && r.LeaseActive() {
		for id, item := range r.items {
			if item.control.pending.Load() != nil ||
				filter.MatchesListing(item.definition, item.parentRoom) && item.room.MayReserveNewSeat(now) {
				room := candidate{id: id}
				if preferFilled {
					occ := item.room.Occupancy()
					room.heldSeats = occ.Connected + occ.Reconnecting + occ.Reserved
				}
				candidates = append(candidates, room)
			}
		}
	}
	r.mu.RUnlock()
	slices.SortFunc(candidates, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(b.heldSeats, a.heldSeats), cmp.Compare(a.id, b.id))
	})
	for _, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return admission.Grant{}, err
		}
		grants, err := r.reserve(ctx, candidate.id, []Character{character}, &filter)
		switch {
		case err == nil:
			return grants[0], nil
		case errors.Is(err, netcode.ErrRoomFull), errors.Is(err, netcode.ErrRoomLocked),
			errors.Is(err, netcode.ErrRoomClosed), errors.Is(err, ErrNotFound):
			continue
		default:
			return admission.Grant{}, err
		}
	}
	return admission.Grant{}, ErrNotFound
}

func (r *Rooms) joinHeldRoom(ctx context.Context, character string) (roomdirectory.RoomView, error) {
	if d := r.directory; d != nil {
		view, err := d.projection().HeldRoom(ctx, character)
		return view, directoryError(err)
	}
	room := r.placementOf(character).room
	if room != nil {
		for _, member := range room.Members() {
			if member.Principal == character {
				return r.Get(room.Name())
			}
		}
	}
	return roomdirectory.RoomView{}, ErrNotFound
}

func (d *roomDirectory) withJoinClaim(ctx context.Context, key, token string, work func() (admission.Grant, error)) (grant admission.Grant, err error) {
	defer func() {
		release, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_, releaseErr := d.store.db.ExecContext(release, `DELETE FROM room_join_claims WHERE filter_key = $1 AND token = $2`, key, token)
		err = errors.Join(err, releaseErr)
	}()
	for {
		seconds := int(roomJoinClaimTTL / time.Second)
		var holder string
		err := d.store.db.QueryRowContext(ctx, `INSERT INTO room_join_claims (filter_key, token, expires_at)
			VALUES ($1, $2, clock_timestamp() + $3::integer * INTERVAL '1 second')
			ON CONFLICT (filter_key) DO UPDATE SET token = EXCLUDED.token,
				expires_at = clock_timestamp() + $3::integer * INTERVAL '1 second'
			WHERE room_join_claims.expires_at <= clock_timestamp()
			RETURNING token`, key, token, seconds).Scan(&holder)
		if err != nil && !IsMissing(err) {
			return admission.Grant{}, err
		}
		if holder == token {
			return work()
		}
		select {
		case <-ctx.Done():
			return admission.Grant{}, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}
