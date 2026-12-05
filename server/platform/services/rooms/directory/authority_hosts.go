package directory

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// pruneFormerHostTx clears an expired incarnation before host registration,
// provided none of its rooms still has a recoverable checkpoint.
func pruneFormerHostTx(ctx context.Context, tx *sql.Tx, host string) error {
	if _, err := lockHosts(ctx, tx, `SELECT id FROM room_hosts WHERE id = $1 AND lease_until <= clock_timestamp() FOR UPDATE`, host); err != nil {
		return err
	}
	_, err := removeHostsTx(ctx, tx, `h.id = $1 AND h.lease_until <= clock_timestamp()`, host)
	return err
}

func SweepExpiredHostsTx(ctx context.Context, tx *sql.Tx) error {
	locked, err := lockHosts(ctx, tx, `SELECT h.id FROM room_hosts h WHERE h.lease_until <= statement_timestamp()
		AND NOT `+hostRetainsCheckpoints+` ORDER BY h.id FOR UPDATE SKIP LOCKED`)
	if err != nil || len(locked) == 0 {
		return err
	}
	// The locking read could miss a checkpoint committing just before expiry.
	removed, err := removeHostsTx(ctx, tx, `h.id = ANY($1)`, locked)
	if err != nil || removed == 0 {
		return err
	}
	return markChanged(ctx, tx, Topic)
}

func ReleaseHostTx(ctx context.Context, tx *sql.Tx, host, incarnation string) error {
	if _, err := lockHosts(ctx, tx, `SELECT id FROM room_hosts WHERE id = $1 AND incarnation = $2 FOR UPDATE`, host, incarnation); err != nil {
		return err
	}
	removed, err := removeHostsTx(ctx, tx, `h.id = $1 AND h.incarnation = $2`, host, incarnation)
	if err != nil {
		return err
	}
	if removed != 0 {
		return markChanged(ctx, tx, Topic)
	}
	// Release authority immediately while retaining the checkpoint and its directory rows.
	retired, err := tx.ExecContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp(), accepts_rooms = FALSE
		WHERE id = $1 AND incarnation = $2 AND lease_until > clock_timestamp()`, host, incarnation)
	return markHostChange(ctx, tx, retired, err)
}

// removeHostsTx preserves the recovery window for guests and previously
// mounted owners when their host's directory rows disappear.
func removeHostsTx(ctx context.Context, tx *sql.Tx, filter string, args ...any) (int, error) {
	var removed int
	err := tx.QueryRowContext(ctx, `WITH removed AS (
		DELETE FROM room_hosts h WHERE (`+filter+`) AND NOT `+hostRetainsCheckpoints+`
		RETURNING h.id, h.incarnation, h.lease_until
	), recovering AS (
		UPDATE personal_world_memberships m
		SET recover_until = LEAST(h.lease_until, statement_timestamp()) + `+PersonalVisitRecoveryGrace+`
		FROM removed h WHERE m.host_id=h.id AND m.host_incarnation=h.incarnation
		AND m.room_id<>'' AND `+visitCanOutliveRoom+`
	) SELECT count(*) FROM removed`, args...).Scan(&removed)
	return removed, err
}

const visitCanOutliveRoom = `m.token<>'' AND (m.temporary_visit OR m.entered_room=m.room_id AND EXISTS (
	SELECT 1 FROM hosted_seats s WHERE s.room_id=m.room_id
	AND s.character_id=m.character_id AND s.access_session_id=m.session_id))`

func markHostChange(ctx context.Context, tx *sql.Tx, result sql.Result, err error) error {
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil || changed == 0 {
		return err
	}
	return markChanged(ctx, tx, Topic)
}

// lockRecoveryHosts serializes takeover with both host leases in ID order.
func lockRecoveryHosts(ctx context.Context, tx *sql.Tx, source, destination string) ([]string, error) {
	return lockHosts(ctx, tx, `SELECT id FROM room_hosts WHERE id IN ($1, $2) ORDER BY id FOR UPDATE`, source, destination)
}

// lockConflictingHosts locks the destination and any existing placement with
// the same durable request or world. The IDs fence pruneConflictingRooms.
func lockConflictingHosts(ctx context.Context, tx *sql.Tx, host, owner, request, world string) ([]string, error) {
	return lockHosts(ctx, tx, `SELECT h.id FROM room_hosts h
		WHERE h.id = $1 OR h.id IN (SELECT r.host_id FROM hosted_rooms r
			WHERE (r.owner_id = $2 AND r.request_id = NULLIF($3, '')) OR r.world_id = NULLIF($4, ''))
		ORDER BY h.id FOR UPDATE`, host, owner, request, world)
}

func pruneConflictingRooms(ctx context.Context, tx *sql.Tx, lockedHosts []string, owner, request, world string) error {
	_, err := tx.ExecContext(ctx, `WITH removed AS (
		DELETE FROM hosted_rooms r USING room_hosts h
		WHERE h.id = r.host_id AND h.id = ANY($1) AND (h.lease_until <= clock_timestamp() OR NOT r.recovery_ready)
		AND NOT `+roomRetainsCheckpoint+` AND ((r.owner_id = $2 AND r.request_id = NULLIF($3, '')) OR r.world_id = NULLIF($4, ''))
		RETURNING r.id,h.id AS host_id,h.incarnation,h.lease_until
	) UPDATE personal_world_memberships m
	SET recover_until = LEAST(h.lease_until, statement_timestamp()) + `+PersonalVisitRecoveryGrace+`
	FROM removed h WHERE m.room_id=h.id AND m.host_id=h.host_id AND m.host_incarnation=h.incarnation
	AND `+visitCanOutliveRoom,
		lockedHosts, owner, request, world)
	return err
}

type HostLoad struct {
	Connections int
	CPU, Memory *float64
	High        bool
}

type HostRegistration struct {
	Node                     Node
	Incarnation              string
	Lease                    time.Duration
	Region                   string
	Modes                    []string
	Fingerprints             map[string]string
	MaxRooms, MaxConnections int
	Load                     HostLoad
}

// RegisterHostTx acquires a host ID after pruning an expired generation.
func RegisterHostTx(ctx context.Context, tx *sql.Tx, host HostRegistration) error {
	fingerprints, err := json.Marshal(host.Fingerprints)
	if err != nil {
		return err
	}
	if err := pruneFormerHostTx(ctx, tx, host.Node.ID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO room_hosts (id, incarnation, api_origin, udp_endpoint, direct_ip, udp_identity, lease_until,
		region, mode_keys, max_rooms, max_connections, connections, cpu_percent, memory_percent, load_high, role, accepts_rooms,
		mode_fingerprints)
		VALUES ($1, $2, $3, $4, $5, $6, clock_timestamp() + $7::integer * INTERVAL '1 second',
		$8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)`, host.Node.ID, host.Incarnation,
		host.Node.API, host.Node.UDP, host.Node.DirectIP, host.Node.UDPIdentity, int(host.Lease/time.Second), host.Region,
		host.Modes, host.MaxRooms, host.MaxConnections, host.Load.Connections, host.Load.CPU, host.Load.Memory, host.Load.High,
		host.Node.Role, host.Node.Role.AllowsRooms(), fingerprints)
	return duplicateRecord(err)
}

// RenewHost updates only the live generation; the caller retires locally if it has expired.
func (r Repository) RenewHost(ctx context.Context, host, incarnation string, lease time.Duration, load HostLoad) (bool, error) {
	result, err := r.db.ExecContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp() + $1::integer * INTERVAL '1 second',
		connections = $4, cpu_percent = $5, memory_percent = $6, load_high = $7
		WHERE id = $2 AND incarnation = $3 AND lease_until > clock_timestamp()`,
		int(lease/time.Second), host, incarnation, load.Connections, load.CPU, load.Memory, load.High)
	if err != nil {
		return false, err
	}
	updated, err := result.RowsAffected()
	return updated == 1, err
}

func (r Repository) StopAllocation(ctx context.Context, host, incarnation string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE room_hosts SET accepts_rooms = FALSE WHERE id = $1 AND incarnation = $2`, host, incarnation)
	return err
}

// PauseHostTx applies an operator request under the live host lock and indicates
// whether the caller should record a change in the same transaction.
func PauseHostTx(ctx context.Context, tx *sql.Tx, host string, paused bool) (bool, error) {
	var accepts, previous bool
	err := tx.QueryRowContext(ctx, `SELECT accepts_rooms, placement_paused FROM room_hosts
		WHERE id = $1 AND role <> 'matchmaker' AND lease_until > clock_timestamp() FOR UPDATE`, host).Scan(&accepts, &previous)
	if isMissing(err) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, err
	}
	if !accepts {
		return false, ErrConflict
	}
	if previous == paused {
		return false, nil
	}
	_, err = tx.ExecContext(ctx, `UPDATE room_hosts SET placement_paused = $2 WHERE id = $1`, host, paused)
	return err == nil, err
}
