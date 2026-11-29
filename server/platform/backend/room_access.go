package backend

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// Player-initiated grants are bound to the requesting game session. A match
// may also grant access on behalf of a party member, outside any one session.
// A saved generation fences delayed allocations from before a full revocation.
type roomAccessRef struct {
	Session    string `json:"session_id,omitempty"`
	Generation *int64 `json:"generation,omitempty"`
}

func roomGrantAllowsSession(bound, requested string) bool {
	return bound == "" || bound == requested
}

func roomAccessFor(user Identity) *roomAccessRef {
	if user.SessionID == "" {
		return nil
	}
	return &roomAccessRef{Session: user.SessionID}
}

func admissionMember(character Character) admissionRef {
	return admissionRef{Account: character.AccountID, Character: character.ID, RoomAccess: character.roomAccess}
}

type roomAccessState struct {
	generation int64
	session    string
	valid      bool // May be used for new grants.
	revoked    bool // A durable request to close an existing seat.
}

func (s *Store) roomAccessStates(ctx context.Context, members []admissionRef) ([]roomAccessState, error) {
	states := make([]roomAccessState, len(members))
	if len(members) == 0 {
		return states, nil
	}
	accounts, sessions := make([]string, len(members)), make([]string, len(members))
	for i, member := range members {
		accounts[i] = member.Account
		if member.RoomAccess != nil {
			sessions[i] = member.RoomAccess.Session
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT candidate.ordinal, COALESCE(a.room_access_generation, -1),
		(candidate.session = '' OR (s.id IS NOT NULL AND s.revoked_at IS NULL)),
		COALESCE(s.room_access_revoked, FALSE)
		FROM unnest($1::varchar[], $2::varchar[]) WITH ORDINALITY AS candidate(account, session, ordinal)
		LEFT JOIN accounts a ON a.id = candidate.account AND a.deletion_requested_at IS NULL
		LEFT JOIN auth_sessions s ON s.id = candidate.session AND s.account_id = a.id AND s.scope = 'game'`,
		accounts, sessions)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ordinal int
		var state roomAccessState
		if err := rows.Scan(&ordinal, &state.generation, &state.valid, &state.revoked); err != nil {
			return nil, err
		}
		state.session = sessions[ordinal-1]
		states[ordinal-1] = state
	}
	return states, rows.Err()
}

func (s *Store) checkRoomAccess(ctx context.Context, members []admissionRef) ([]roomAccessState, error) {
	states, err := s.roomAccessStates(ctx, members)
	if err != nil {
		return nil, err
	}
	for i, member := range members {
		state := states[i]
		if state.generation < 0 {
			return nil, ErrForbidden
		}
		if !state.valid {
			return nil, ErrUnauthorized
		}
		if ref := member.RoomAccess; ref != nil && ref.Generation != nil && *ref.Generation != state.generation {
			return nil, ErrForbidden
		}
	}
	return states, nil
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

func (r *Rooms) reapRoomAccessLocked(ctx context.Context) error {
	if r.store == nil || len(r.placements) == 0 {
		return nil
	}
	changed, after, err := r.store.roomAccessChanges(ctx, r.roomAccessAfter)
	if err != nil || len(changed) == 0 {
		return err
	}
	if err := r.revokeRoomAccessLocked(ctx, changed); err != nil {
		return err
	}
	r.roomAccessAfter = after
	return nil
}

// The admission lock ensures a late sweep only removes placements that are
// outdated when inspected against the committed revocation state.
func (r *Rooms) revokeRoomAccessLocked(ctx context.Context, accounts map[string]struct{}) error {
	var refs []admissionRef
	for id, placement := range r.placements {
		if _, changed := accounts[placement.account]; changed {
			refs = append(refs, admissionRef{Account: placement.account, Character: id, RoomAccess: &roomAccessRef{Session: placement.access.session}})
		}
	}
	states, err := r.store.roomAccessStates(ctx, refs)
	if err != nil {
		return err
	}
	var failures []error
	for i, ref := range refs {
		state := states[i]
		placed := r.placements[ref.Character]
		// Account deletion uses its own cleanup, which also discards the
		// account's checkpoints and closes rooms it owns.
		if state.generation < 0 || !state.revoked && placed.access.generation == state.generation {
			continue
		}
		if err := placed.room.Leave(ctx, ref.Character); err != nil && !errors.Is(err, netcode.ErrRoomClosed) {
			failures = append(failures, err)
			continue
		}
		// Reap also releases absent seats. A temporarily failed checkpoint
		// must not hold up processing later account revocations.
		_ = r.releaseSeat(ctx, placed.room.Name(), ref.Character)
	}
	return errors.Join(failures...)
}

func (r *Rooms) revokePlacement(ctx context.Context, character string, placed placement) error {
	if err := placed.room.Leave(ctx, character); err != nil && !errors.Is(err, netcode.ErrRoomClosed) {
		return err
	}
	return r.releaseSeat(ctx, placed.room.Name(), character)
}

func (r *Rooms) revokeRoomAccess(ctx context.Context, account string) error {
	r.admitMu.Lock()
	defer r.admitMu.Unlock()
	if r.store == nil || len(r.placements) == 0 {
		return nil
	}
	return r.revokeRoomAccessLocked(ctx, map[string]struct{}{account: {}})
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
