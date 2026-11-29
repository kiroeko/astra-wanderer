package backend

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/hoststats"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

const hostLease = 12 * time.Second
const roomOccupancyBatchSize = 256

type roomDirectory struct {
	store         *Store
	node          roomdirectory.Node
	incarnation   string
	key           [32]byte
	deadline      atomic.Pointer[time.Time]
	client        *http.Client
	placement     HostClusterOptions
	sampler       *hoststats.Sampler
	snapshot      func() hoststats.Snapshot
	network       *netcode.Server
	recoveryModes map[string]string // mode key -> checkpoint-compatible ruleset

	occupancyMu      sync.Mutex
	occupancySweepMu sync.Mutex
	occupancyAfter   string // Last room in the attempted batch, protected by occupancySweepMu.
}

type HostClusterOptions struct {
	Placement  HostPlacementConfig
	SelectHost HostPlacementPolicy
}

// ValidClusterKey checks whether a shared host credential can be used for routing.
func ValidClusterKey(key string) bool { return len(key) >= 32 && len(key) <= 256 }

// EnableCluster acquires this process's host lease before starting its HTTP
// and UDP listeners. All hosts share a database and a host credential.
func (r *Rooms) EnableCluster(ctx context.Context, store *Store, key string, options HostClusterOptions) error {
	if r.directory != nil || !r.node.Role.Valid() || store == nil || !ValidClusterKey(key) ||
		!validHostOrigin(r.node.API) {
		return ErrInvalid
	}
	if err := options.Placement.Validate(); err != nil {
		return err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	sampler := hoststats.NewSampler()
	d := &roomDirectory{
		store: store, node: r.node, incarnation: rand.Text(), key: sha256.Sum256([]byte(key)),
		placement: options, sampler: sampler, snapshot: sampler.Snapshot, network: r.network,
		client: &http.Client{Transport: transport, Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
	started := time.Now()
	load := d.placementLoad()
	var limits netcode.ServerLimits
	if r.network != nil {
		limits = r.network.Limits()
	}
	modes := make([]string, 0, len(r.modes))
	d.recoveryModes = make(map[string]string)
	for key, mode := range r.modes {
		if mode.Parent == "" {
			modes = append(modes, key)
			if !mode.Persistent && mode.Options.Recovery != nil && mode.Options.Ruleset != "" {
				d.recoveryModes[key] = mode.Options.Ruleset
			}
		}
	}
	slices.Sort(modes)
	_, err := InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
		if _, err := lockDirectoryHosts(ctx, tx, `SELECT id FROM room_hosts WHERE id = $1 AND lease_until <= clock_timestamp() FOR UPDATE`, r.node.ID); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM room_hosts h WHERE h.id = $1 AND h.lease_until <= clock_timestamp() AND NOT `+hostRetainsCheckpoints, r.node.ID); err != nil {
			return struct{}{}, err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO room_hosts (id, incarnation, api_origin, udp_endpoint, direct_ip, udp_identity, lease_until,
			region, mode_keys, max_rooms, max_connections, connections, cpu_percent, memory_percent, load_high, role, accepts_rooms)
			VALUES ($1, $2, $3, $4, $5, $6, clock_timestamp() + $7::integer * INTERVAL '1 second',
			$8, $9, $10, $11, $12, $13, $14, $15, $16, $17)`, r.node.ID, d.incarnation,
			r.node.API, r.node.UDP, r.node.DirectIP, r.node.UDPIdentity, int(hostLease/time.Second),
			options.Placement.Region, modes, limits.MaxRooms, limits.MaxConnections,
			load.connections, load.cpu, load.memory, load.high, r.node.Role, r.node.Role.AllowsRooms())
		return struct{}{}, DuplicateRecord(err)
	})
	if err != nil {
		return err
	}
	d.setDeadline(started)
	r.directory = d
	return nil
}

func validHostOrigin(origin string) bool {
	if len(origin) > 512 || !validOrigin(origin) {
		return false
	}
	value, _ := url.Parse(origin)
	if value.Scheme == "https" {
		return true
	}
	address, err := netip.ParseAddr(value.Hostname())
	return err == nil && address.IsLoopback()
}

func (d *roomDirectory) setDeadline(started time.Time) {
	// The renewal started at or before PostgreSQL extended the lease. Retire this
	// host earlier to leave time for a tick and transport shutdown.
	deadline := started.Add(hostLease - time.Second)
	d.deadline.Store(&deadline)
}

func (d *roomDirectory) active() bool {
	return time.Now().Before(*d.deadline.Load())
}

func (d *roomDirectory) renew(ctx context.Context) error {
	started := time.Now()
	if !d.active() {
		return roomdirectory.ErrUnavailable
	}
	load := d.placementLoad()
	result, err := d.store.db.ExecContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp() + $1::integer * INTERVAL '1 second',
		connections = $4, cpu_percent = $5, memory_percent = $6, load_high = $7
		WHERE id = $2 AND incarnation = $3 AND lease_until > clock_timestamp()`,
		int(hostLease/time.Second), d.node.ID, d.incarnation, load.connections, load.cpu, load.memory, load.high)
	if err != nil {
		return err
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if updated != 1 {
		d.deadline.Store(&started)
		return roomdirectory.ErrUnavailable
	}
	if !d.active() {
		return roomdirectory.ErrUnavailable
	}
	d.setDeadline(started)
	return nil
}

func (r *Rooms) LeaseActive() bool { return r.directory == nil || r.directory.active() }

func (d *roomDirectory) stopAllocation(ctx context.Context) error {
	_, err := d.store.db.ExecContext(ctx, `UPDATE room_hosts SET accepts_rooms = FALSE WHERE id = $1 AND incarnation = $2`,
		d.node.ID, d.incarnation)
	return err
}

func (r *Rooms) refreshDirectory(ctx context.Context) error {
	d := r.directory
	if d == nil || !d.active() {
		return nil
	}
	if r.Draining() {
		if err := d.stopAllocation(ctx); err != nil {
			return err
		}
	}
	_, err := InTx(ctx, d.store, func(tx *sql.Tx) (struct{}, error) {
		locked, err := lockDirectoryHosts(ctx, tx, `SELECT h.id FROM room_hosts h WHERE h.lease_until <= statement_timestamp()
			AND NOT `+hostRetainsCheckpoints+` ORDER BY h.id FOR UPDATE SKIP LOCKED`)
		if err != nil || len(locked) == 0 {
			return struct{}{}, err
		}
		// Use a statement taken after the host locks. A checkpoint committing
		// just before lease expiry may not have been visible to the scan.
		removed, err := tx.ExecContext(ctx, `DELETE FROM room_hosts h WHERE h.id = ANY($1) AND NOT `+hostRetainsCheckpoints, locked)
		return struct{}{}, markLiveChange(ctx, tx, roomdirectory.Topic, removed, err)
	})
	if err != nil {
		return err
	}
	if len(d.recoveryModes) != 0 {
		if err := d.dropAbandonedRecoveryStages(ctx); err != nil {
			return err
		}
	}
	if _, err := d.store.db.ExecContext(ctx, `DELETE FROM room_join_claims WHERE filter_key IN (
		SELECT filter_key FROM room_join_claims WHERE expires_at <= statement_timestamp()
		ORDER BY expires_at, filter_key LIMIT 128 FOR UPDATE SKIP LOCKED
	)`); err != nil {
		return err
	}
	bans, err := d.bannedAccounts(ctx)
	if err != nil {
		return err
	}
	for account, until := range bans {
		if err := r.EnforceBan(ctx, account, until); err != nil {
			return err
		}
	}
	return r.refreshOccupancy(ctx)
}

func (r *Rooms) refreshOccupancy(ctx context.Context) error {
	d := r.directory
	if !d.occupancySweepMu.TryLock() {
		return nil
	}
	defer d.occupancySweepMu.Unlock()
	if !r.mu.TryRLock() {
		return nil
	}
	roomIDs := slices.Sorted(maps.Keys(r.items))
	r.mu.RUnlock()
	start, found := slices.BinarySearch(roomIDs, d.occupancyAfter)
	if found {
		start++
	}
	if start > 0 && start < len(roomIDs) {
		roomIDs = slices.Concat(roomIDs[start:], roomIDs[:start])
	}
	for ids := range slices.Chunk(roomIDs, roomOccupancyBatchSize) {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Yield to an immediate publication rather than waiting under the
		// maintenance deadline. Both paths hold this lock from sampling to commit.
		if !d.occupancyMu.TryLock() {
			return nil
		}
		if !r.mu.TryRLock() {
			d.occupancyMu.Unlock()
			return nil
		}
		patches := make(map[string]roomdirectory.Occupancy, len(ids))
		for _, id := range ids {
			item, found := r.items[id]
			if found && !item.room.Closed() {
				patches[id] = roomdirectory.RoomOccupancy(r.withOccupancy(roomdirectory.RoomView{}, item.room))
			}
		}
		r.mu.RUnlock()
		// Resume beyond this attempt even if it consumes the deadline. The tail
		// of a large directory should still refresh when an earlier batch is slow.
		d.occupancyAfter = ids[len(ids)-1]
		if len(patches) == 0 {
			d.occupancyMu.Unlock()
			continue
		}
		_, err := InTx(ctx, d.store, func(tx *sql.Tx) (struct{}, error) {
			// The database may still execute a cancelled statement. It can only
			// publish this batch after a successful patch and explicit commit.
			return struct{}{}, roomdirectory.PatchOccupancy(ctx, tx, d.node.ID, d.incarnation, patches)
		})
		d.occupancyMu.Unlock()
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *Rooms) publishOccupancy(ctx context.Context, id string) (roomdirectory.RoomView, error) {
	d := r.directory
	if d == nil {
		return r.Get(id)
	}
	// Maintenance and immediate admission edits use the same lock to
	// sample and publish. Neither can later overwrite newer occupancy.
	d.occupancyMu.Lock()
	defer d.occupancyMu.Unlock()
	view, err := r.Get(id)
	if err != nil {
		return roomdirectory.RoomView{}, err
	}
	_, err = InTx(ctx, d.store, func(tx *sql.Tx) (struct{}, error) {
		var current string
		err := tx.QueryRowContext(ctx, `SELECT r.id`+roomdirectory.LiveRoom+
			` AND r.id = $1 AND h.id = $2 AND h.incarnation = $3 FOR UPDATE`, id, d.node.ID, d.incarnation).Scan(&current)
		if IsMissing(err) {
			err = roomdirectory.ErrUnavailable
		}
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, roomdirectory.PatchOccupancy(ctx, tx, d.node.ID, d.incarnation, map[string]roomdirectory.Occupancy{view.ID: roomdirectory.RoomOccupancy(view)})
	})
	return view, err
}

// ReleaseHost is called after the transport and its rooms have stopped.
func (r *Rooms) ReleaseHost(ctx context.Context) error {
	if r.directory == nil {
		return nil
	}
	d := r.directory
	d.client.CloseIdleConnections()
	_, err := InTx(ctx, d.store, func(tx *sql.Tx) (struct{}, error) {
		if _, err := lockDirectoryHosts(ctx, tx, `SELECT id FROM room_hosts WHERE id = $1 AND incarnation = $2 FOR UPDATE`, d.node.ID, d.incarnation); err != nil {
			return struct{}{}, err
		}
		removed, err := tx.ExecContext(ctx, `DELETE FROM room_hosts h WHERE h.id = $1 AND h.incarnation = $2 AND NOT `+hostRetainsCheckpoints, d.node.ID, d.incarnation)
		if err != nil {
			return struct{}{}, err
		}
		if count, err := removed.RowsAffected(); err != nil || count != 0 {
			return struct{}{}, markLiveChange(ctx, tx, roomdirectory.Topic, removed, err)
		}
		// The local transport is already stopped. Release authority immediately
		// while retaining the expiring checkpoint and its directory rows.
		retired, err := tx.ExecContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp(), accepts_rooms = FALSE
			WHERE id = $1 AND incarnation = $2 AND lease_until > clock_timestamp()`, d.node.ID, d.incarnation)
		return struct{}{}, markLiveChange(ctx, tx, roomdirectory.Topic, retired, err)
	})
	return err
}

func (d *roomDirectory) publish(ctx context.Context, view roomdirectory.RoomView, requestID, joinFilterKey string, matchRoom bool) error {
	data, err := json.Marshal(view)
	if err != nil {
		return err
	}
	var original any
	if requestID != "" {
		request, err := json.Marshal(view.CreateRoom)
		if err != nil {
			return err
		}
		original = string(request)
	}
	_, err = InTx(ctx, d.store, func(tx *sql.Tx) (struct{}, error) {
		if joinFilterKey != "" {
			var token string
			err := tx.QueryRowContext(ctx, `SELECT token FROM room_join_claims WHERE filter_key = $1
				AND token = $2 AND expires_at > clock_timestamp() FOR UPDATE`, joinFilterKey, requestID).Scan(&token)
			if IsMissing(err) {
				err = roomdirectory.ErrUnavailable
			}
			if err != nil {
				return struct{}{}, err
			}
		}
		var lockedHosts []string
		conflictKey := requestID != "" || view.WorldID != ""
		if conflictKey {
			// Lock the destination and any conflicting owner/world placement in host ID
			// order. A lease renewal already in flight must resolve before pruning.
			locked, err := lockDirectoryHosts(ctx, tx, `SELECT h.id FROM room_hosts h
				WHERE h.id = $1 OR h.id IN (SELECT r.host_id FROM hosted_rooms r
					WHERE (r.owner_id = $2 AND r.request_id = NULLIF($3, '')) OR r.world_id = NULLIF($4, ''))
				ORDER BY h.id FOR UPDATE`, d.node.ID, view.Owner, requestID, view.WorldID)
			if err != nil {
				return struct{}{}, err
			}
			lockedHosts = locked
		}
		var acceptsRooms, placementPaused, loadHigh bool
		if err := tx.QueryRowContext(ctx, `SELECT accepts_rooms, placement_paused, load_high FROM room_hosts
			WHERE id = $1 AND incarnation = $2 AND role <> 'matchmaker' AND lease_until > clock_timestamp() FOR UPDATE`,
			d.node.ID, d.incarnation).Scan(&acceptsRooms, &placementPaused, &loadHigh); err != nil {
			if IsMissing(err) {
				return struct{}{}, roomdirectory.ErrUnavailable
			}
			return struct{}{}, err
		}
		if view.ParentRoom == "" && (!acceptsRooms || placementPaused || loadHigh) {
			return struct{}{}, netcode.ErrRoomLocked
		}
		var owner string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 AND deletion_requested_at IS NULL FOR UPDATE`, view.Owner).Scan(&owner); err != nil {
			if IsMissing(err) {
				return struct{}{}, ErrForbidden
			}
			return struct{}{}, err
		}
		if conflictKey {
			if _, err := tx.ExecContext(ctx, `DELETE FROM hosted_rooms r USING room_hosts h
				WHERE h.id = r.host_id AND h.id = ANY($1) AND h.lease_until <= clock_timestamp()
				AND NOT `+roomRetainsCheckpoint+` AND ((r.owner_id = $2 AND r.request_id = NULLIF($3, '')) OR r.world_id = NULLIF($4, ''))`,
				lockedHosts, view.Owner, requestID, view.WorldID); err != nil {
				return struct{}{}, err
			}
		}
		if view.ParentRoom == "" {
			var rooms int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*)`+roomdirectory.LiveRoom+` AND r.owner_id = $1 AND r.parent_room_id IS NULL`, view.Owner).Scan(&rooms); err != nil {
				return struct{}{}, err
			}
			if rooms >= maxRoomsPerAccount {
				return struct{}{}, netcode.ErrRoomBusy
			}
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO hosted_rooms (id, host_id, owner_id, mode_key, parent_room_id, world_id,
			request_id, create_request, unlisted, snapshot, checkpoint_enabled, match_room)
			SELECT $1, h.id, $3, $4, NULLIF($5, ''), NULLIF($6, ''), NULLIF($7, ''), $8::jsonb, $9, $10::jsonb, $13, $14
			FROM room_hosts h WHERE h.id = $2 AND h.incarnation = $11 AND h.lease_until > clock_timestamp()
			AND ($12 = '' OR EXISTS (
				SELECT 1 FROM room_join_claims WHERE filter_key = $12 AND token = $7 AND expires_at > clock_timestamp()
			))`, view.ID, d.node.ID, view.Owner, view.Mode,
			view.ParentRoom, view.WorldID, requestID, original, view.Unlisted, string(data), d.incarnation, joinFilterKey,
			view.ParentRoom == "" && view.WorldID == "" && d.recoveryModes[view.Mode] != "", matchRoom)
		if err != nil {
			return struct{}{}, DuplicateRecord(err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return struct{}{}, err
		}
		if changed != 1 {
			return struct{}{}, roomdirectory.ErrUnavailable
		}
		if err := markLive(ctx, tx, roomdirectory.Topic); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, admission.RequireOpen(ctx, tx, view.Mode)
	})
	return err
}

func (d *roomDirectory) remove(ctx context.Context, id string) error {
	result, err := d.store.db.ExecContext(ctx, `DELETE FROM hosted_rooms r USING room_hosts h
		WHERE h.id = r.host_id AND r.id = $1 AND h.id = $2 AND h.incarnation = $3 AND h.lease_until > clock_timestamp()`, id, d.node.ID, d.incarnation)
	return markLiveChange(ctx, d.store.db, roomdirectory.Topic, result, err)
}

// claim commits an all-or-nothing placement for this group before the runtime
// room is allowed to issue UDP credentials. A row is held until the runtime
// seat ends or its host lease expires.
func (d *roomDirectory) claim(ctx context.Context, room string, characters []Character) error {
	ordered := slices.Clone(characters)
	slices.SortFunc(ordered, func(a, b Character) int { return strings.Compare(a.ID, b.ID) })
	ids := make([]string, len(ordered))
	for i, character := range ordered {
		ids[i] = character.ID
	}
	_, err := InTx(ctx, d.store, func(tx *sql.Tx) (struct{}, error) {
		lockedHosts, err := lockDirectoryHosts(ctx, tx, `SELECT h.id FROM room_hosts h
			WHERE h.id = $1 OR h.id IN (SELECT r.host_id FROM hosted_seats s JOIN hosted_rooms r ON s.room_id = r.id
				WHERE s.character_id = ANY($2)) ORDER BY h.id FOR SHARE`, d.node.ID, ids)
		if err != nil {
			return struct{}{}, err
		}
		var mode string
		var checkpointEnabled bool
		if err := tx.QueryRowContext(ctx, `SELECT r.mode_key, r.checkpoint_enabled`+roomdirectory.LiveRoom+
			` AND r.id = $1 AND h.id = $2 AND h.incarnation = $3 AND EXISTS (
				SELECT 1 FROM accounts a WHERE a.id = r.owner_id AND a.deletion_requested_at IS NULL) FOR SHARE OF r`,
			room, d.node.ID, d.incarnation).Scan(&mode, &checkpointEnabled); err != nil {
			if IsMissing(err) {
				return struct{}{}, roomdirectory.ErrUnavailable
			}
			return struct{}{}, err
		}
		for _, character := range ordered {
			var banned bool
			var generation int64
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(banned_until > clock_timestamp(), FALSE), room_access_generation FROM accounts
				WHERE id = $1 AND deletion_requested_at IS NULL FOR SHARE`, character.AccountID).Scan(&banned, &generation); err != nil {
				if IsMissing(err) {
					return struct{}{}, ErrForbidden
				}
				return struct{}{}, err
			}
			if banned {
				return struct{}{}, ErrForbidden
			}
			var session string
			if access := character.roomAccess; checkpointEnabled && access != nil {
				session = access.Session
				if access.Generation != nil && *access.Generation != generation {
					return struct{}{}, ErrForbidden
				}
				if err := lockRecoverySession(ctx, tx, character.AccountID, session); err != nil {
					return struct{}{}, err
				}
			}
			var placed string
			err := tx.QueryRowContext(ctx, `SELECT room_id FROM hosted_seats WHERE character_id = $1 FOR UPDATE`, character.ID).Scan(&placed)
			if err == nil {
				if placed != room {
					// The directory sweeper can lag the lease deadline. Move the existing
					// unique seat only after its locked authoritative lease has expired.
					result, err := tx.ExecContext(ctx, `UPDATE hosted_seats s SET room_id = $1, access_generation = $4, access_session_id = NULLIF($5, '')
						FROM hosted_rooms r JOIN room_hosts h ON h.id = r.host_id
						WHERE s.character_id = $2 AND s.room_id = r.id AND h.id = ANY($3)
						AND h.lease_until <= clock_timestamp() AND NOT `+roomRetainsCheckpoint, room, character.ID, lockedHosts, generation, session)
					if err != nil {
						return struct{}{}, err
					}
					changed, err := result.RowsAffected()
					if err != nil {
						return struct{}{}, err
					}
					if changed != 1 {
						return struct{}{}, ErrConflict
					}
				}
				continue
			}
			if !IsMissing(err) {
				return struct{}{}, err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO hosted_seats (character_id, room_id, access_generation, access_session_id)
				VALUES ($1, $2, $3, NULLIF($4, ''))`, character.ID, room, generation, session); err != nil {
				return struct{}{}, DuplicateRecord(err)
			}
		}
		return struct{}{}, admission.RequireOpen(ctx, tx, mode)
	})
	return err
}

func lockDirectoryHosts(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var locked []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		locked = append(locked, id)
	}
	return locked, rows.Err()
}

func (d *roomDirectory) bannedAccounts(ctx context.Context) (map[string]time.Time, error) {
	rows, err := d.store.db.QueryContext(ctx, `SELECT DISTINCT a.id, a.banned_until FROM hosted_seats s
		JOIN hosted_rooms r ON r.id = s.room_id JOIN characters c ON c.id = s.character_id
		JOIN accounts a ON a.id = c.account_id WHERE r.host_id = $1 AND a.banned_until > statement_timestamp()`, d.node.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]time.Time)
	for rows.Next() {
		var account string
		var until time.Time
		if err := rows.Scan(&account, &until); err != nil {
			return nil, err
		}
		result[account] = until
	}
	return result, rows.Err()
}

func (d *roomDirectory) releaseSeat(ctx context.Context, room, character string) error {
	_, err := d.store.db.ExecContext(ctx, `DELETE FROM hosted_seats s
		USING hosted_rooms r JOIN room_hosts h ON h.id = r.host_id
		WHERE r.id = s.room_id AND s.character_id = $1 AND r.id = $2 AND h.incarnation = $3 AND h.lease_until > clock_timestamp()`, character, room, d.incarnation)
	return err
}

func (d *roomDirectory) hasSeat(ctx context.Context, room, character string) (bool, error) {
	var id string
	err := d.store.db.QueryRowContext(ctx, `SELECT s.character_id FROM hosted_seats s JOIN hosted_rooms r ON r.id = s.room_id
		JOIN room_hosts h ON h.id = r.host_id WHERE s.character_id = $1 AND r.id = $2 AND h.lease_until > statement_timestamp() AND r.recovery_ready`,
		character, room).Scan(&id)
	if IsMissing(err) {
		return false, nil
	}
	return err == nil, err
}

func (d *roomDirectory) projection() roomdirectory.Repository {
	return roomdirectory.New(d.store.db)
}

func (d *roomDirectory) list(ctx context.Context, user, mode string) ([]roomdirectory.RoomView, error) {
	return d.projection().Search(ctx, user, roomdirectory.SearchQuery{Mode: mode, Limit: 256})
}

func (d *roomDirectory) room(ctx context.Context, id string) (roomdirectory.RoomView, error) {
	view, err := d.projection().Get(ctx, id)
	return view, directoryError(err)
}

func directoryError(err error) error {
	switch {
	case errors.Is(err, roomdirectory.ErrInvalid):
		return ErrInvalid
	case errors.Is(err, roomdirectory.ErrNotFound):
		return ErrNotFound
	case errors.Is(err, roomdirectory.ErrConflict):
		return ErrConflict
	}
	return err
}
