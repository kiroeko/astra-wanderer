package backend

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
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
	publicationTried   bool // Used by the startup and shutdown owner.
	client             *http.Client
	placement          HostClusterOptions
	sampler            *hoststats.Sampler
	snapshot           func() hoststats.Snapshot
	network            *netcode.Server
	modeFingerprints   map[string]string
	modeKeys           []string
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

// ConfigureCluster prepares the local directory and routing credentials.
// The host has no lease or placement entry until PublishHost succeeds.
func (r *Rooms) ConfigureCluster(ctx context.Context, store *Store, key string, options HostClusterOptions) error {
	if r.directory != nil || !r.node.Role.Valid() || store == nil || (r.store != nil && r.store != store) || !ValidClusterKey(key) ||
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
	d.modeKeys = modes
	r.directory = d
	return nil
}

// PublishHost starts the authority lease once the configured host is ready to
// accept traffic. The startup owner calls it once, before starting lease renewal.
func (r *Rooms) PublishHost(ctx context.Context) error {
	d := r.directory
	if d == nil || d.publicationTried {
		return ErrInvalid
	}
	d.publicationTried = true
	var limits netcode.ServerLimits
	if r.network != nil {
		limits = r.network.Limits()
	}
	load := d.placementLoad()
	started := time.Now()
	_, err := InTx(ctx, d.store, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, roomdirectory.RegisterHostTx(ctx, tx, roomdirectory.HostRegistration{
			Node: d.node, Incarnation: d.incarnation, Lease: hostLease, Region: d.placement.Placement.Region,
			Modes: d.modeKeys, Fingerprints: d.modeFingerprints, MaxRooms: limits.MaxRooms, MaxConnections: limits.MaxConnections, Load: load,
		})
	})
	if err != nil {
		return directoryError(err)
	}
	d.setDeadline(started)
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
	deadline := d.deadline.Load()
	return deadline != nil && time.Now().Before(*deadline)
}

func (d *roomDirectory) renew(ctx context.Context) error {
	started := time.Now()
	if !d.active() {
		return roomdirectory.ErrUnavailable
	}
	load := d.placementLoad()
	updated, err := d.projection().RenewHost(ctx, d.node.ID, d.incarnation, hostLease, load)
	if err != nil {
		return err
	}
	if !updated {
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
	return d.projection().StopAllocation(ctx, d.node.ID, d.incarnation)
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
		return struct{}{}, roomdirectory.SweepExpiredHostsTx(ctx, tx)
	})
	if err != nil {
		return err
	}
	if err := d.projection().EndExpiredMapVisits(ctx); err != nil {
		return err
	}
	if len(d.recoveryModes) != 0 {
		if err := d.projection().DropAbandonedRecoveryStages(ctx); err != nil {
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

func (d *roomDirectory) lockControlledRoom(ctx context.Context, tx *sql.Tx, room string) error {
	return roomdirectory.LockControlledRoomTx(ctx, tx, room, d.node.ID, d.incarnation)
}

// ReleaseHost is called after the transport and its rooms have stopped.
func (r *Rooms) ReleaseHost(ctx context.Context) error {
	if r.directory == nil {
		return nil
	}
	d := r.directory
	d.client.CloseIdleConnections()
	if !d.publicationTried {
		return nil
	}
	// Even an unsuccessful publication may have committed before losing its
	// response. ReleaseHostTx fences cleanup by this process's incarnation.
	_, err := InTx(ctx, d.store, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, roomdirectory.ReleaseHostTx(ctx, tx, d.node.ID, d.incarnation)
	})
	return err
}

func (d *roomDirectory) publish(ctx context.Context, view roomdirectory.RoomView, requestID, joinFilterKey string, matchRoom bool) error {
	_, err := d.publishCreation(ctx, view, requestID, joinFilterKey, matchRoom, nil)
	return err
}

// publishCreation says whether a failed publication still needs durable cleanup.
// Preparation runs while the directory row is still private to this transaction.
func (d *roomDirectory) publishCreation(ctx context.Context, view roomdirectory.RoomView, requestID, joinFilterKey string,
	matchRoom bool, prepare func(*sql.Tx) error) (bool, error) {
	prepared := false
	_, err := InTx(ctx, d.store, func(tx *sql.Tx) (struct{}, error) {
		if err := roomdirectory.PublishRoomTx(ctx, tx, d.node.ID, d.incarnation, view, requestID, joinFilterKey,
			d.recoveryEnabled(view), matchRoom, maxRoomsPerAccount); err != nil {
			return struct{}{}, err
		}
		if err := admission.RequireOpen(ctx, tx, view.Mode); err != nil {
			return struct{}{}, err
		}
		if prepare != nil {
			if err := prepare(tx); err != nil {
				return struct{}{}, err
			}
		}
		prepared = true
		return struct{}{}, nil
	})
	if err == nil || !prepared {
		return false, directoryError(err)
	}
	// The server may have committed before the caller timed out or lost its
	// connection. Check the exact authority and generated room ID once more.
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	ready, lookupErr := InTx(work, d.store, func(tx *sql.Tx) (bool, error) {
		return roomdirectory.RoomPublicationTx(work, tx, d.node.ID, d.incarnation, view.ID)
	})
	if lookupErr != nil {
		return true, errors.Join(directoryError(err), fmt.Errorf("verify room publication: %w", lookupErr))
	}
	if ready {
		return false, nil
	}
	return false, directoryError(err)
}

func (d *roomDirectory) remove(ctx context.Context, id string) error {
	return d.removeWithResultBoundary(ctx, id, 0, 0, nil)
}

func (d *roomDirectory) removeWithResultBoundary(ctx context.Context, id string, epoch uint64, through netcode.Tick, ordered []netcode.Tick) error {
	ticks := resultTicks(through, ordered)
	_, err := InTx(ctx, d.store, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, roomdirectory.RemoveRoomTx(ctx, tx, id, d.node.ID, d.incarnation, epoch, through, ticks)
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
		if err != roomdirectory.ErrConflict {
			return fmt.Errorf("%w (%v)", ErrConflict, err)
		}
		return ErrConflict
	case errors.Is(err, roomdirectory.ErrForbidden):
		return ErrForbidden
	case errors.Is(err, roomdirectory.ErrUnauthorized):
		return ErrUnauthorized
	case errors.Is(err, roomdirectory.ErrWorldSettling):
		return errPersonalWorldRecovering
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
