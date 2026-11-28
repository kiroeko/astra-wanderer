package backend

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/netcode"
)

const (
	roomJoinClaimTTL       = 15 * time.Second
	roomJoinRequestTimeout = 6 * time.Second
)

// JoinRoomFilter matches a public room of the requested mode and labels.
// Labels omitted by the caller do not restrict the search.
type JoinRoomFilter struct {
	Mode   string            `json:"mode"`
	Labels map[string]string `json:"labels,omitempty"`
}

func (filter JoinRoomFilter) matches(room RoomView) bool {
	return room.Mode == filter.Mode && room.ParentRoom == "" && !room.Unlisted && matchesLabels(room.Labels, filter.Labels)
}

func (filter JoinRoomFilter) key() string {
	// The JSON encoding orders map keys and gives label sets with the same
	// meaning a single key across hosts.
	data, _ := json.Marshal(filter)
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

// JoinOrCreate reserves one seat for a verified character. When no matching
// public room accepts the character, it creates one using the same labels.
func (r *Rooms) JoinOrCreate(ctx context.Context, character Character, filter JoinRoomFilter, name string) (JoinGrant, error) {
	mode, found := r.modes[filter.Mode]
	if !found || !mode.validLabels(filter.Labels) || !ValidKey(character.ID, 64) || !ValidKey(character.AccountID, 64) {
		return JoinGrant{}, ErrInvalid
	}
	if mode.Persistent || mode.Parent != "" {
		return JoinGrant{}, ErrForbidden
	}
	if name = strings.TrimSpace(name); name == "" {
		name = mode.Name
		if !validName(name) {
			name = mode.Key
		}
	}
	if !validName(name) {
		return JoinGrant{}, ErrInvalid
	}
	filter.Labels = maps.Clone(filter.Labels)
	if r.directory == nil {
		r.joinMu.Lock()
		defer r.joinMu.Unlock()
		return r.joinOrCreate(ctx, character, filter, name, "", "")
	}
	ctx, cancel := context.WithTimeout(ctx, roomJoinRequestTimeout)
	defer cancel()
	key, token := filter.key(), rand.Text()
	return r.directory.withJoinClaim(ctx, key, token, func() (JoinGrant, error) {
		return r.joinOrCreate(ctx, character, filter, name, key, token)
	})
}

func (r *Rooms) joinOrCreate(ctx context.Context, character Character, filter JoinRoomFilter, name, key, token string) (JoinGrant, error) {
	if err := ctx.Err(); err != nil {
		return JoinGrant{}, err
	}
	member := []Character{character}
	reserve := func(room RoomView) (JoinGrant, error) {
		grants, err := r.reserveHosted(ctx, room, member, &filter)
		if err != nil {
			return JoinGrant{}, err
		}
		return grants[0], nil
	}
	held, err := r.joinHeldRoom(ctx, character.ID)
	if err == nil {
		if !filter.matches(held) {
			return JoinGrant{}, ErrConflict
		}
		return reserve(held)
	}
	if !errors.Is(err, ErrNotFound) {
		return JoinGrant{}, err
	}

	const pageSize = 64
	for offset := 0; ; offset += pageSize {
		// Directory occupancy can lag one update. Ask the owning room
		// about capacity so an expired ticket does not trigger a new room.
		candidates, err := r.search(ctx, "", roomQuery{mode: filter.Mode, labels: filter.Labels, limit: pageSize, offset: offset})
		if err != nil {
			return JoinGrant{}, err
		}
		for _, candidate := range candidates {
			grant, err := reserve(candidate)
			if errors.Is(err, netcode.ErrRoomFull) || errors.Is(err, netcode.ErrRoomLocked) ||
				errors.Is(err, netcode.ErrRoomClosed) || errors.Is(err, ErrNotFound) {
				continue
			}
			// A remote call may have issued a ticket before timing out.
			// Let the next attempt recover the existing seat.
			return grant, err
		}
		if len(candidates) < pageSize {
			break
		}
	}
	room, err := r.allocateRoom(ctx, character.AccountID, CreateRoom{Name: name, Mode: filter.Mode, Labels: filter.Labels}, token, false, key)
	if err != nil {
		return JoinGrant{}, err
	}
	return reserve(room)
}

func (r *Rooms) joinHeldRoom(ctx context.Context, character string) (RoomView, error) {
	if d := r.directory; d != nil {
		return scanRoom(d.store.db.QueryRowContext(ctx, `SELECT r.snapshot`+liveRoom+
			` AND r.id = (SELECT room_id FROM hosted_seats WHERE character_id = ?)`, character))
	}
	r.admitMu.Lock()
	defer r.admitMu.Unlock()
	room := r.placements[character].room
	if room != nil {
		for _, member := range room.Members() {
			if member.Principal == character {
				return r.Get(room.Name())
			}
		}
	}
	return RoomView{}, ErrNotFound
}

func (d *roomDirectory) withJoinClaim(ctx context.Context, key, token string, work func() (JoinGrant, error)) (grant JoinGrant, err error) {
	defer func() {
		release, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_, releaseErr := d.store.db.ExecContext(release, `DELETE FROM room_join_claims WHERE filter_key = ? AND token = ?`, key, token)
		err = errors.Join(err, releaseErr)
	}()
	for {
		seconds := int(roomJoinClaimTTL / time.Second)
		result, err := d.store.db.ExecContext(ctx, `INSERT INTO room_join_claims (filter_key, token, expires_at)
			VALUES (?, ?, UTC_TIMESTAMP(6) + INTERVAL ? SECOND)
			ON DUPLICATE KEY UPDATE
				token = IF(expires_at <= UTC_TIMESTAMP(6), ?, token),
				expires_at = IF(expires_at <= UTC_TIMESTAMP(6), UTC_TIMESTAMP(6) + INTERVAL ? SECOND, expires_at)`,
			key, token, seconds, token, seconds)
		if err != nil {
			return JoinGrant{}, err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return JoinGrant{}, err
		}
		if changed != 0 {
			var holder string
			err := d.store.db.QueryRowContext(ctx, `SELECT token FROM room_join_claims
				WHERE filter_key = ? AND expires_at > UTC_TIMESTAMP(6)`, key).Scan(&holder)
			if err != nil && !IsMissing(err) {
				return JoinGrant{}, err
			}
			if holder == token {
				return work()
			}
		}
		select {
		case <-ctx.Done():
			return JoinGrant{}, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func (a *API) joinOrCreateRoom(w http.ResponseWriter, r *http.Request, user Identity) error {
	var input struct {
		JoinRoomFilter
		Character string `json:"character_id"`
		Name      string `json:"name"`
	}
	if err := ReadJSON(w, r, &input); err != nil || !ValidKey(input.Character, 64) {
		return ErrInvalid
	}
	character, err := a.store.Character(r.Context(), user.ID, input.Character)
	if err != nil {
		return err
	}
	grant, err := a.rooms.JoinOrCreate(r.Context(), character, input.JoinRoomFilter, input.Name)
	if err == nil {
		writeJSON(w, http.StatusCreated, grant)
	}
	return err
}
