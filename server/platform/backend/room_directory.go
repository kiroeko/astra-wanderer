package backend

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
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
	store              *Store
	node               roomdirectory.Node
	incarnation        string
	key                [32]byte
	deadline           atomic.Pointer[time.Time]
	client             *http.Client
	placement          HostClusterOptions
	sampler            *hoststats.Sampler
	snapshot           func() hoststats.Snapshot
	network            *netcode.Server
	modeFingerprints   map[string]string
	recoveryModes      map[string]string // mode key -> checkpoint-compatible ruleset
	personalRecovery   map[string]bool
	publicCacheScope   string
	publicCacheMetrics publicRoomCacheMetrics

	occupancySweepMu sync.Mutex
	occupancyAfter   string // Last room in the attempted batch, protected by occupancySweepMu.
}

type HostClusterOptions struct {
	Placement  HostPlacementConfig
	SelectHost HostPlacementPolicy
	// ModeFingerprints optionally verifies the effective contract for every top-level mode.
	ModeFingerprints     map[string]string
	PublicDirectoryCache roomdirectory.PublicPageCache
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
	if options.PublicDirectoryCache != nil {
		var database string
		var startedAt time.Time
		if err := store.db.QueryRowContext(ctx, `SELECT oid::text, pg_postmaster_start_time()
			FROM pg_catalog.pg_database WHERE datname = current_database()`).Scan(&database, &startedAt); err != nil {
			return err
		}
		d.publicCacheScope = database + ":" + startedAt.UTC().Format(time.RFC3339Nano)
	}
	started := time.Now()
	load := d.placementLoad()
	var limits netcode.ServerLimits
	if r.network != nil {
		limits = r.network.Limits()
	}
	modes := make([]string, 0, len(r.modes))
	d.recoveryModes = make(map[string]string)
	d.personalRecovery = make(map[string]bool)
	for key, mode := range r.modes {
		if mode.Parent == "" {
			modes = append(modes, key)
			if !mode.Persistent && mode.Options.Recovery != nil && mode.Options.Ruleset != "" {
				d.recoveryModes[key] = mode.Options.Ruleset
				d.personalRecovery[key] = mode.PersonalWorld
			}
		}
	}
	slices.Sort(modes)
	d.modeFingerprints = make(map[string]string, len(options.ModeFingerprints))
	if options.ModeFingerprints != nil {
		if len(options.ModeFingerprints) != len(modes) {
			return ErrInvalid
		}
		for _, mode := range modes {
			fingerprint := options.ModeFingerprints[mode]
			raw, err := hex.DecodeString(fingerprint)
			if err != nil || len(raw) != sha256.Size || hex.EncodeToString(raw) != fingerprint {
				return ErrInvalid
			}
			d.modeFingerprints[mode] = fingerprint
		}
	}
	fingerprints, err := json.Marshal(d.modeFingerprints)
	if err != nil {
		return err
	}
	_, err = InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
		if _, err := roomdirectory.LockHosts(ctx, tx, `SELECT id FROM room_hosts WHERE id = $1 AND lease_until <= clock_timestamp() FOR UPDATE`, r.node.ID); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM room_hosts h WHERE h.id = $1 AND h.lease_until <= clock_timestamp() AND NOT `+hostRetainsCheckpoints, r.node.ID); err != nil {
			return struct{}{}, err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO room_hosts (id, incarnation, api_origin, udp_endpoint, direct_ip, udp_identity, lease_until,
			region, mode_keys, max_rooms, max_connections, connections, cpu_percent, memory_percent, load_high, role, accepts_rooms,
			mode_fingerprints)
			VALUES ($1, $2, $3, $4, $5, $6, clock_timestamp() + $7::integer * INTERVAL '1 second',
			$8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)`, r.node.ID, d.incarnation,
			r.node.API, r.node.UDP, r.node.DirectIP, r.node.UDPIdentity, int(hostLease/time.Second),
			options.Placement.Region, modes, limits.MaxRooms, limits.MaxConnections,
			load.connections, load.cpu, load.memory, load.high, r.node.Role, r.node.Role.AllowsRooms(), fingerprints)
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
		locked, err := roomdirectory.LockHosts(ctx, tx, `SELECT h.id FROM room_hosts h WHERE h.lease_until <= statement_timestamp()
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
	bans, err := d.seats().BannedAccounts(ctx, d.node.ID)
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
		if !r.mu.TryRLock() {
			return nil
		}
		patches := make(map[string]roomdirectory.Occupancy, len(ids))
		repair := ""
		locked := make([]chan struct{}, 0, len(ids))
		for _, id := range ids {
			item, found := r.items[id]
			if !found || item.room.Closed() {
				continue
			}
			select {
			case item.control.lock <- struct{}{}:
				if item.control.pending.Load() != nil {
					repair = id
					<-item.control.lock
					continue
				}
				locked = append(locked, item.control.lock)
				patches[id] = roomdirectory.RoomOccupancy(r.withOccupancy(roomdirectory.RoomView{}, item.room))
			default:
				// Let the room's current edit publish its state first.
			}
		}
		r.mu.RUnlock()
		// Resume beyond this attempt even if it consumes the deadline. The tail
		// of a large directory should still refresh when an earlier batch is slow.
		d.occupancyAfter = ids[len(ids)-1]
		if len(patches) != 0 {
			_, err := InTx(ctx, d.store, func(tx *sql.Tx) (struct{}, error) {
				// The database may still execute a cancelled statement. It can only
				// publish this batch after a successful patch and explicit commit.
				return struct{}{}, roomdirectory.PatchOccupancy(ctx, tx, d.node.ID, d.incarnation, patches)
			})
			for _, control := range locked {
				<-control
			}
			if err != nil {
				return err
			}
		}
		if repair != "" {
			work, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
			if release, err := r.lockRoomControl(work, repair); err == nil {
				release()
			}
			cancel()
		}
	}
	return nil
}

func (r *Rooms) publishOccupancy(ctx context.Context, id string) (roomdirectory.RoomView, error) {
	release, err := r.lockRoomControl(ctx, id)
	if err != nil {
		return roomdirectory.RoomView{}, err
	}
	defer release()
	return r.publishControlledOccupancy(ctx, id)
}

func (r *Rooms) publishControlledOccupancy(ctx context.Context, id string) (roomdirectory.RoomView, error) {
	view, err := r.Get(id)
	if err != nil || r.directory == nil {
		return view, err
	}
	_, err = InTx(ctx, r.directory.store, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, r.directory.publishOccupancyTx(ctx, tx, view)
	})
	return view, err
}

func (d *roomDirectory) publishOccupancyTx(ctx context.Context, tx *sql.Tx, view roomdirectory.RoomView) error {
	if err := d.lockControlledRoom(ctx, tx, view.ID); err != nil {
		return err
	}
	return roomdirectory.PatchOccupancy(ctx, tx, d.node.ID, d.incarnation,
		map[string]roomdirectory.Occupancy{view.ID: roomdirectory.RoomOccupancy(view)})
}

// Only the affected room row is held during a control write. Lease/authority
// is also checked in the actual projection statement.
func (d *roomDirectory) lockControlledRoom(ctx context.Context, tx *sql.Tx, room string) error {
	var current string
	// Lock the room first, then use a new statement snapshot to check
	// the lease in case the lock waited beyond the authority deadline.
	err := tx.QueryRowContext(ctx, `SELECT id FROM hosted_rooms
		WHERE id = $1 AND host_id = $2 AND recovery_ready FOR UPDATE`, room, d.node.ID).Scan(&current)
	if err == nil {
		err = tx.QueryRowContext(ctx, `SELECT id FROM room_hosts
			WHERE id = $1 AND incarnation = $2 AND lease_until > clock_timestamp()`, d.node.ID, d.incarnation).Scan(&current)
	}
	if IsMissing(err) {
		return roomdirectory.ErrUnavailable
	}
	return err
}

// ReleaseHost is called after the transport and its rooms have stopped.
func (r *Rooms) ReleaseHost(ctx context.Context) error {
	if r.directory == nil {
		return nil
	}
	d := r.directory
	d.client.CloseIdleConnections()
	_, err := InTx(ctx, d.store, func(tx *sql.Tx) (struct{}, error) {
		if _, err := roomdirectory.LockHosts(ctx, tx, `SELECT id FROM room_hosts WHERE id = $1 AND incarnation = $2 FOR UPDATE`, d.node.ID, d.incarnation); err != nil {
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
			locked, err := roomdirectory.LockHosts(ctx, tx, `SELECT h.id FROM room_hosts h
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
				WHERE h.id = r.host_id AND h.id = ANY($1) AND (h.lease_until <= clock_timestamp() OR NOT r.recovery_ready)
				AND NOT `+roomdirectory.RoomRetainsCheckpoint+` AND ((r.owner_id = $2 AND r.request_id = NULLIF($3, '')) OR r.world_id = NULLIF($4, ''))`,
				lockedHosts, view.Owner, requestID, view.WorldID); err != nil {
				return struct{}{}, err
			}
		}
		if view.Personal && view.WorldID != "" {
			if err := waitForRetiredResults(ctx, tx, view.WorldID, view.Mode); err != nil {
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
			)) AND ($5 = '' OR $6 = '' OR EXISTS (
				SELECT 1 FROM hosted_rooms p WHERE p.id = $5 AND p.host_id = h.id AND p.world_id = $6
			))`, view.ID, d.node.ID, view.Owner, view.Mode,
			view.ParentRoom, view.WorldID, requestID, original, view.Unlisted, string(data), d.incarnation, joinFilterKey,
			d.recoveryEnabled(view), matchRoom)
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
		if view.ParentRoom == "" && !view.Unlisted {
			if err := roomdirectory.MarkModeChanged(ctx, tx, view.Mode); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, admission.RequireOpen(ctx, tx, view.Mode)
	})
	return err
}

func (d *roomDirectory) remove(ctx context.Context, id string) error {
	return d.removeWithResultBoundary(ctx, id, 0, 0, nil)
}

func (d *roomDirectory) removeWithResultBoundary(ctx context.Context, id string, epoch uint64, through netcode.Tick, ordered []netcode.Tick) error {
	ticks := resultTicks(through, ordered)
	_, err := InTx(ctx, d.store, func(tx *sql.Tx) (struct{}, error) {
		if len(ticks) > 0 {
			// Wait for the live result transaction before taking the removal
			// statement's snapshot of the ordered result receipts.
			var source string
			err := tx.QueryRowContext(ctx, `WITH authority AS MATERIALIZED (SELECT id FROM room_hosts
				WHERE id = $2 AND incarnation = $3 AND lease_until > clock_timestamp() FOR SHARE)
				SELECT r.id FROM hosted_rooms r JOIN authority h ON h.id = r.host_id WHERE r.id = $1 FOR UPDATE OF r`,
				id, d.node.ID, d.incarnation).Scan(&source)
			if err != nil && !IsMissing(err) {
				return struct{}{}, err
			}
		}
		_, err := tx.ExecContext(ctx, `WITH source AS MATERIALIZED (
		SELECT id, incarnation FROM room_hosts WHERE id = $2 AND incarnation = $3 AND lease_until > clock_timestamp() FOR SHARE
	), removed AS (
		DELETE FROM hosted_rooms r USING source h WHERE h.id = r.host_id AND r.id = $1
		RETURNING r.id, r.world_id, r.mode_key, r.host_id, h.incarnation,
		(r.parent_room_id IS NULL AND NOT r.unlisted AND r.recovery_ready) AS public
	), retained AS (
		INSERT INTO room_result_retirements (room_id, world_id, mode_key, host_id, holder_incarnation, room_epoch, through_tick, pending_ordered_ticks)
		SELECT r.id, r.world_id, r.mode_key, r.host_id, r.incarnation, $5::numeric, $6::bigint,
		ARRAY(SELECT DISTINCT pending.tick FROM unnest($7::bigint[]) pending(tick)
			WHERE NOT EXISTS (SELECT 1 FROM room_ordered_result_receipts o
				WHERE o.room_id = r.id AND o.holder_incarnation = r.incarnation AND o.tick = pending.tick))
		FROM removed r WHERE r.world_id IS NOT NULL AND $6::bigint > 0
	) INSERT INTO live_topics (topic) SELECT $4 || mode_key FROM removed WHERE public
	ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1`, id, d.node.ID, d.incarnation, roomdirectory.ModeTopicPrefix,
			strconv.FormatUint(epoch, 10), through, ticks)
		return struct{}{}, err
	})
	return err
}

func (d *roomDirectory) seats() admission.Seats {
	return admission.NewSeats(d.store.db)
}

func (d *roomDirectory) seatAuthority() admission.HostAuthority {
	return admission.HostAuthority{HostID: d.node.ID, Incarnation: d.incarnation}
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

func seatError(err error) error {
	switch err {
	case admission.ErrConflict:
		return ErrConflict
	case admission.ErrForbidden:
		return ErrForbidden
	case admission.ErrUnauthorized:
		return ErrUnauthorized
	case admission.ErrNotFound:
		return ErrNotFound
	}
	return err
}
