package backend

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

func roomGrantAllowsSession(bound, requested string) bool {
	return bound == "" || bound == requested
}

func roomAccessFor(user Identity) *admission.AccessRef {
	if user.SessionID == "" {
		return nil
	}
	return &admission.AccessRef{Session: user.SessionID}
}

func admissionMember(character Character) admission.Member {
	return admission.Member{Account: character.AccountID, Character: character.ID, RoomAccess: character.roomAccess}
}

func admissionMembers(characters []Character) []admission.Member {
	members := make([]admission.Member, len(characters))
	for i, character := range characters {
		members[i] = admissionMember(character)
	}
	return members
}

const roomAccessTopic = "room-access"
const roomAccessSweepSize = 32

// A single revision row orders committed changes across accounts and hosts.
// An account only needs its latest entry because readers inspect current state.
func markRoomAccessChange(ctx context.Context, tx *sql.Tx, account string) error {
	_, err := tx.ExecContext(ctx, `WITH changed AS (
		INSERT INTO live_topics (topic) VALUES ($1)
		ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1 RETURNING revision
	)
	INSERT INTO room_access_changes (account_id, revision) SELECT $2, revision FROM changed
	ON CONFLICT (account_id) DO UPDATE SET revision = EXCLUDED.revision`, roomAccessTopic, account)
	return err
}

func (s *Store) roomAccessBookmark(ctx context.Context) (int64, error) {
	var revision int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM live_topics WHERE topic = $1), 0)`,
		roomAccessTopic).Scan(&revision)
	return revision, err
}

func (s *Store) roomAccessChanges(ctx context.Context, after int64) (map[string]struct{}, int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT account_id, revision FROM room_access_changes WHERE revision > $1
		ORDER BY revision LIMIT $2`, after, roomAccessSweepSize)
	if err != nil {
		return nil, after, err
	}
	defer rows.Close()
	var accounts map[string]struct{}
	for rows.Next() {
		var account string
		if err := rows.Scan(&account, &after); err != nil {
			return nil, after, err
		}
		if accounts == nil {
			accounts = make(map[string]struct{})
		}
		accounts[account] = struct{}{}
	}
	return accounts, after, rows.Err()
}

// The watermark is taken before the first admission check. All subsequent
// seats are checked against PostgreSQL before they are added to the index.
func (r *Rooms) initializeRoomAccess(ctx context.Context) error {
	r.roomAccessMu.Lock()
	ready := r.roomAccessReady
	r.roomAccessMu.Unlock()
	if ready {
		return nil
	}
	after, err := r.store.roomAccessBookmark(ctx)
	if err != nil {
		return err
	}
	r.roomAccessMu.Lock()
	defer r.roomAccessMu.Unlock()
	if !r.roomAccessReady {
		r.roomAccessAfter = after
		r.roomAccessReady = true
	}
	return nil
}

func (r *Rooms) reapRoomAccess(ctx context.Context) error {
	r.roomAccessMu.Lock()
	after, ready := r.roomAccessAfter, r.roomAccessReady
	r.roomAccessMu.Unlock()
	if r.store == nil || !ready {
		return nil
	}
	changed, next, err := r.store.roomAccessChanges(ctx, after)
	if err != nil || len(changed) == 0 {
		return err
	}
	// Recovery installs restored placements under the exclusive barrier.
	// Ordinary admissions advertise their principals before checking access.
	if !r.admitMu.TryRLock() {
		return nil
	}
	placements := r.placementAccounts()
	r.admitMu.RUnlock()
	complete, err := r.applyRoomRevocations(ctx, changed, placements, false)
	if err != nil || !complete {
		return err
	}
	r.roomAccessMu.Lock()
	r.roomAccessAfter = next
	r.roomAccessMu.Unlock()
	return nil
}

func (r *Rooms) applyRoomRevocations(ctx context.Context, accounts map[string]struct{}, placements map[string]string, wait bool) (bool, error) {
	complete := true
	var failures []error
	for _, character := range slices.Sorted(maps.Keys(placements)) {
		account := placements[character]
		if _, changed := accounts[account]; !changed {
			continue
		}
		err := r.checkRoomRevocation(ctx, account, character, wait)
		if !wait && errors.Is(err, netcode.ErrRoomBusy) {
			complete = false
		} else if err != nil {
			failures = append(failures, err)
		}
	}
	return complete, errors.Join(failures...)
}

func (r *Rooms) checkRoomRevocation(ctx context.Context, account, character string, wait bool) error {
	release, err := r.lockCharacterTransitions(ctx, wait, character)
	if err != nil {
		return err
	}
	defer release()
	placed := r.placementOf(character)
	if placed.room == nil || placed.account != account {
		return nil
	}
	refs := []admission.Member{{Account: account, Character: character, RoomAccess: &admission.AccessRef{Session: placed.access.Session}}}
	states, err := admission.NewSeats(r.store.db).AccessStates(ctx, refs)
	if err != nil {
		return err
	}
	state := states[0]
	// Account retirement also discards checkpoints and closes owned rooms.
	if state.Generation < 0 {
		return nil
	}
	if !state.Revoked && placed.access.Generation == state.Generation {
		if placed.personalWorld == "" {
			return nil
		}
		present, err := r.store.hasPersonalPresence(ctx, placed.personalWorld, placed.room.Name(), character, placed.access.Session)
		if err != nil || present {
			return err
		}
	}
	if err := placed.room.Leave(ctx, character); err != nil && !errors.Is(err, netcode.ErrRoomClosed) {
		return err
	}
	// The next sweep retries a temporarily failed checkpoint and release.
	_ = r.releaseSeat(ctx, placed.room.Name(), character)
	return nil
}

func (r *Rooms) revokePlacement(ctx context.Context, character string, placed placement) error {
	if err := placed.room.Leave(ctx, character); err != nil && !errors.Is(err, netcode.ErrRoomClosed) {
		return err
	}
	return r.releaseSeat(ctx, placed.room.Name(), character)
}

func (r *Rooms) revokeRoomAccess(ctx context.Context, account string) error {
	if r.store == nil {
		return nil
	}
	_, err := r.applyRoomRevocations(ctx, map[string]struct{}{account: {}}, r.placementAccounts(), true)
	return err
}

const roomAccessCleanupSuffix = "/revoke-room-access"

func (a *API) registerRoomAccessCleanup(d *roomDirectory) {
	a.handle("POST "+accountRetireRoomPath+"{account}"+roomAccessCleanupSuffix, func(w http.ResponseWriter, r *http.Request) error {
		if !d.authenticated(r) {
			return ErrForbidden
		}
		account := r.PathValue("account")
		if !ValidKey(account, 64) {
			return ErrInvalid
		}
		return emptyResponse(w, a.rooms.revokeRoomAccess(r.Context(), account))
	})
}

func (a *API) expediteRoomAccessCleanup(parent context.Context, account string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), time.Second)
	defer cancel()
	if err := a.rooms.revokeRoomAccess(ctx, account); err != nil {
		a.logger.Warn("Session room cleanup delayed", "account", account)
	}
	if a.rooms.directory == nil {
		return
	}
	nodes, err := a.store.deletionRoomHosts(ctx, account)
	if err != nil {
		a.logger.Warn("Session room hosts unavailable", "account", account)
		return
	}
	for _, node := range nodes {
		if node.ID == a.rooms.node.ID {
			continue
		}
		_, err := hostCall[struct{}](ctx, a.rooms.directory, node, http.MethodPost, accountRetireRoomPath+account+roomAccessCleanupSuffix, nil)
		if err != nil {
			// Each authoritative process checks its own placements during
			// maintenance; an unavailable host does not undo the revocation.
			a.logger.Warn("Remote session room cleanup delayed", "account", account, "node", node.ID)
		}
	}
}
