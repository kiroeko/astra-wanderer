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

	"github.com/kiroeko/astra-wanderer/server/platform/netcode"
)

const hostLease = 12 * time.Second

var errHostUnavailable = errors.New("room host is unavailable")

type roomDirectory struct {
	store       *Store
	node        Node
	incarnation string
	key         [32]byte
	deadline    atomic.Pointer[time.Time]
	client      *http.Client
	occupancyMu sync.Mutex
}

// ValidClusterKey checks whether a shared host credential can be used for routing.
func ValidClusterKey(key string) bool { return len(key) >= 32 && len(key) <= 256 }

// EnableCluster acquires this process's host lease before starting its HTTP
// and UDP listeners. All hosts share a database and a host credential.
func (r *Rooms) EnableCluster(ctx context.Context, store *Store, key string) error {
	if r.directory != nil || store == nil || !ValidClusterKey(key) ||
		!validHostOrigin(r.node.API) {
		return ErrInvalid
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	d := &roomDirectory{
		store: store, node: r.node, incarnation: rand.Text(), key: sha256.Sum256([]byte(key)),
		client: &http.Client{Transport: transport, Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
	started := time.Now()
	_, err := InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
		if _, err := tx.ExecContext(ctx, `DELETE FROM room_hosts WHERE id = $1 AND lease_until <= clock_timestamp()`, r.node.ID); err != nil {
			return struct{}{}, err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO room_hosts (id, incarnation, api_origin, udp_endpoint, direct_ip, udp_identity, lease_until)
			VALUES ($1, $2, $3, $4, $5, $6, clock_timestamp() + $7::integer * INTERVAL '1 second')`, r.node.ID, d.incarnation,
			r.node.API, r.node.UDP, r.node.DirectIP, r.node.UDPIdentity, int(hostLease/time.Second))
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
		return errHostUnavailable
	}
	result, err := d.store.db.ExecContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp() + $1::integer * INTERVAL '1 second'
		WHERE id = $2 AND incarnation = $3 AND lease_until > clock_timestamp()`,
		int(hostLease/time.Second), d.node.ID, d.incarnation)
	if err != nil {
		return err
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if updated != 1 {
		d.deadline.Store(&started)
		return errHostUnavailable
	}
	if !d.active() {
		return errHostUnavailable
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

func (d *roomDirectory) allocationHosts(ctx context.Context) ([]Node, error) {
	rows, err := d.store.db.QueryContext(ctx, `SELECT h.id, h.api_origin, h.udp_endpoint, h.direct_ip, h.udp_identity FROM room_hosts h
		WHERE h.accepts_rooms AND h.lease_until > statement_timestamp()
		ORDER BY (SELECT COUNT(*) FROM hosted_rooms r WHERE r.host_id = h.id), h.id <> $1, h.id`, d.node.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hosts []Node
	for rows.Next() {
		var node Node
		if err := rows.Scan(&node.ID, &node.API, &node.UDP, &node.DirectIP, &node.UDPIdentity); err != nil {
			return nil, err
		}
		hosts = append(hosts, node)
	}
	return hosts, rows.Err()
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
	removed, err := d.store.db.ExecContext(ctx, `DELETE FROM room_hosts WHERE lease_until <= statement_timestamp()`)
	if err := markLiveChange(ctx, d.store.db, roomTopic, removed, err); err != nil {
		return err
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
	r.mu.RLock()
	roomIDs := slices.Sorted(maps.Keys(r.items))
	r.mu.RUnlock()
	for _, id := range roomIDs {
		if _, err := r.publishOccupancy(ctx, id, false); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}

func (r *Rooms) publishOccupancy(ctx context.Context, id string, confirm bool) (RoomView, error) {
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
		return RoomView{}, err
	}
	if confirm {
		_, err = InTx(ctx, d.store, func(tx *sql.Tx) (struct{}, error) {
			var current string
			err := tx.QueryRowContext(ctx, `SELECT r.id`+liveRoom+
				` AND r.id = $1 AND h.id = $2 AND h.incarnation = $3 FOR UPDATE`, id, d.node.ID, d.incarnation).Scan(&current)
			if IsMissing(err) {
				err = errHostUnavailable
			}
			if err != nil {
				return struct{}{}, err
			}
			return struct{}{}, d.patchOccupancy(ctx, tx, view)
		})
		return view, err
	}
	return view, d.update(ctx, view)
}

// ReleaseHost is called after the transport and its rooms have stopped.
func (r *Rooms) ReleaseHost(ctx context.Context) error {
	if r.directory == nil {
		return nil
	}
	d := r.directory
	d.client.CloseIdleConnections()
	removed, err := d.store.db.ExecContext(ctx, `DELETE FROM room_hosts WHERE id = $1 AND incarnation = $2`, d.node.ID, d.incarnation)
	return markLiveChange(ctx, d.store.db, roomTopic, removed, err)
}

const liveRoom = ` FROM hosted_rooms r JOIN room_hosts h ON h.id = r.host_id WHERE h.lease_until > statement_timestamp()`

func (d *roomDirectory) list(ctx context.Context, user, mode string) ([]RoomView, error) {
	return d.search(ctx, user, roomQuery{mode: mode, limit: 256})
}

func (d *roomDirectory) room(ctx context.Context, id string) (RoomView, error) {
	return scanRoom(d.store.db.QueryRowContext(ctx, `SELECT r.snapshot`+liveRoom+` AND r.id = $1`, id))
}

func (d *roomDirectory) byRequest(ctx context.Context, owner, requestID string, request CreateRoom) (RoomView, error) {
	var snapshot, original []byte
	err := d.store.db.QueryRowContext(ctx, `SELECT r.snapshot, r.create_request`+liveRoom+
		` AND r.owner_id = $1 AND r.request_id = $2`, owner, requestID).Scan(&snapshot, &original)
	if IsMissing(err) {
		return RoomView{}, ErrNotFound
	}
	if err != nil {
		return RoomView{}, err
	}
	var created CreateRoom
	if err := json.Unmarshal(original, &created); err != nil {
		return RoomView{}, err
	}
	if !sameRoomRequest(request, created) {
		return RoomView{}, ErrConflict
	}
	var room RoomView
	err = json.Unmarshal(snapshot, &room)
	return room, err
}

func scanRoom(row rowScanner) (RoomView, error) {
	var data []byte
	if err := row.Scan(&data); err != nil {
		if IsMissing(err) {
			return RoomView{}, ErrNotFound
		}
		return RoomView{}, err
	}
	var room RoomView
	err := json.Unmarshal(data, &room)
	return room, err
}

func (d *roomDirectory) publish(ctx context.Context, view RoomView, requestID, joinFilterKey string) error {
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
				err = errHostUnavailable
			}
			if err != nil {
				return struct{}{}, err
			}
		}
		var count string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM room_hosts WHERE id = $1 AND incarnation = $2
			AND lease_until > clock_timestamp() FOR UPDATE`, d.node.ID, d.incarnation).Scan(&count); err != nil {
			if IsMissing(err) {
				return struct{}{}, errHostUnavailable
			}
			return struct{}{}, err
		}
		var owner string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 FOR UPDATE`, view.Owner).Scan(&owner); err != nil {
			return struct{}{}, err
		}
		if view.ParentRoom == "" {
			var rooms int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*)`+liveRoom+` AND r.owner_id = $1 AND r.parent_room_id IS NULL`, view.Owner).Scan(&rooms); err != nil {
				return struct{}{}, err
			}
			if rooms >= maxRoomsPerAccount {
				return struct{}{}, netcode.ErrRoomBusy
			}
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO hosted_rooms (id, host_id, owner_id, mode_key, parent_room_id, world_id,
			request_id, create_request, unlisted, snapshot)
			SELECT $1, h.id, $3, $4, NULLIF($5, ''), NULLIF($6, ''), NULLIF($7, ''), $8::jsonb, $9, $10::jsonb
			FROM room_hosts h WHERE h.id = $2 AND h.incarnation = $11 AND h.lease_until > clock_timestamp()
			AND ($12 = '' OR EXISTS (
				SELECT 1 FROM room_join_claims WHERE filter_key = $12 AND token = $7 AND expires_at > clock_timestamp()
			))`, view.ID, d.node.ID, view.Owner, view.Mode,
			view.ParentRoom, view.WorldID, requestID, original, view.Unlisted, string(data), d.incarnation, joinFilterKey)
		if err != nil {
			return struct{}{}, DuplicateRecord(err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return struct{}{}, err
		}
		if changed != 1 {
			return struct{}{}, errHostUnavailable
		}
		return struct{}{}, markLive(ctx, tx, roomTopic)
	})
	return err
}

func (d *roomDirectory) update(ctx context.Context, view RoomView) error {
	return d.patchOccupancy(ctx, d.store.db, view)
}

func (d *roomDirectory) patchOccupancy(ctx context.Context, writer liveWriter, view RoomView) error {
	// Refresh views may predate a listing update. Only write fields that the
	// simulation produces so a stale view cannot restore old discovery data.
	data, err := json.Marshal(map[string]any{
		"accepting": view.Accepting, "capacity": view.Capacity, "connected": view.Connected,
		"reconnecting": view.Reconnecting, "reserved": view.Reserved, "reservation_seconds": view.ReservationSeconds,
	})
	if err != nil {
		return err
	}
	result, err := writer.ExecContext(ctx, `UPDATE hosted_rooms r SET snapshot = r.snapshot || $1::jsonb
		FROM room_hosts h WHERE h.id = r.host_id AND r.id = $2 AND h.id = $3 AND h.incarnation = $4
		AND h.lease_until > clock_timestamp() AND NOT r.snapshot @> $1::jsonb`,
		string(data), view.ID, d.node.ID, d.incarnation)
	return markLiveChange(ctx, writer, roomTopic, result, err)
}

func (d *roomDirectory) remove(ctx context.Context, id string) error {
	result, err := d.store.db.ExecContext(ctx, `DELETE FROM hosted_rooms r USING room_hosts h
		WHERE h.id = r.host_id AND r.id = $1 AND h.id = $2 AND h.incarnation = $3`, id, d.node.ID, d.incarnation)
	return markLiveChange(ctx, d.store.db, roomTopic, result, err)
}

// claim commits an all-or-nothing placement for this group before the runtime
// room is allowed to issue UDP credentials. A row is held until the runtime
// seat ends or its host lease expires.
func (d *roomDirectory) claim(ctx context.Context, room string, characters []Character) error {
	ordered := slices.Clone(characters)
	slices.SortFunc(ordered, func(a, b Character) int { return strings.Compare(a.ID, b.ID) })
	_, err := InTx(ctx, d.store, func(tx *sql.Tx) (struct{}, error) {
		var owner string
		if err := tx.QueryRowContext(ctx, `SELECT r.host_id`+liveRoom+
			` AND r.id = $1 AND h.incarnation = $2 FOR SHARE`, room, d.incarnation).Scan(&owner); err != nil {
			if IsMissing(err) {
				return struct{}{}, errHostUnavailable
			}
			return struct{}{}, err
		}
		for _, character := range ordered {
			var banned bool
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(banned_until > clock_timestamp(), FALSE) FROM accounts
				WHERE id = $1 FOR SHARE`, character.AccountID).Scan(&banned); err != nil {
				return struct{}{}, err
			}
			if banned {
				return struct{}{}, ErrForbidden
			}
			var placed string
			err := tx.QueryRowContext(ctx, `SELECT room_id FROM hosted_seats WHERE character_id = $1 FOR UPDATE`, character.ID).Scan(&placed)
			if err == nil {
				if placed != room {
					return struct{}{}, ErrConflict
				}
				continue
			}
			if !IsMissing(err) {
				return struct{}{}, err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO hosted_seats (character_id, room_id) VALUES ($1, $2)`, character.ID, room); err != nil {
				return struct{}{}, DuplicateRecord(err)
			}
		}
		return struct{}{}, nil
	})
	return err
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
		WHERE r.id = s.room_id AND s.character_id = $1 AND r.id = $2 AND h.incarnation = $3`, character, room, d.incarnation)
	return err
}

func (d *roomDirectory) hasSeat(ctx context.Context, room, character string) (bool, error) {
	var id string
	err := d.store.db.QueryRowContext(ctx, `SELECT s.character_id FROM hosted_seats s JOIN hosted_rooms r ON r.id = s.room_id
		JOIN room_hosts h ON h.id = r.host_id WHERE s.character_id = $1 AND r.id = $2 AND h.lease_until > statement_timestamp()`,
		character, room).Scan(&id)
	if IsMissing(err) {
		return false, nil
	}
	return err == nil, err
}

func (d *roomDirectory) host(ctx context.Context, id string) (Node, error) {
	var result Node
	err := d.store.db.QueryRowContext(ctx, `SELECT id, api_origin, udp_endpoint, direct_ip, udp_identity FROM room_hosts
		WHERE id = $1 AND lease_until > statement_timestamp()`, id).Scan(&result.ID, &result.API, &result.UDP, &result.DirectIP, &result.UDPIdentity)
	if errors.Is(err, sql.ErrNoRows) {
		return Node{}, errHostUnavailable
	}
	return result, err
}

func (d *roomDirectory) hosts(ctx context.Context) ([]Node, error) {
	rows, err := d.store.db.QueryContext(ctx, `SELECT id, api_origin, udp_endpoint, direct_ip, udp_identity FROM room_hosts
		WHERE lease_until > statement_timestamp() ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]Node, 0)
	for rows.Next() {
		var node Node
		if err := rows.Scan(&node.ID, &node.API, &node.UDP, &node.DirectIP, &node.UDPIdentity); err != nil {
			return nil, err
		}
		result = append(result, node)
	}
	return result, rows.Err()
}
