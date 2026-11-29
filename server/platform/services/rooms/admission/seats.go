package admission

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

var (
	ErrConflict     = errors.New("seat ownership conflicts")
	ErrForbidden    = errors.New("seat access denied")
	ErrUnauthorized = errors.New("seat login is unauthorized")
	ErrNotFound     = errors.New("seat location was not found")
)

// HostAuthority distinguishes a live host lease from an old process with
// the same host ID.
type HostAuthority struct {
	HostID      string
	Incarnation string
}

// Seats owns durable reservations. Simulation and transport reservations are
// still made by the owning room.
type Seats struct {
	db *sql.DB
}

func NewSeats(db *sql.DB) Seats { return Seats{db: db} }

func seatWriteConflict(err error) error {
	var state interface{ SQLState() string }
	if errors.As(err, &state) && state.SQLState() == "23505" {
		return ErrConflict
	}
	return err
}

// Claim commits an all-or-nothing placement for this group before the runtime
// room is allowed to issue UDP credentials. A row is held until the runtime
// seat ends or its host lease expires.
func (r Seats) Claim(ctx context.Context, authority HostAuthority, room string, members []Member) error {
	ordered := slices.Clone(members)
	slices.SortFunc(ordered, func(a, b Member) int { return strings.Compare(a.Character, b.Character) })
	ids := make([]string, len(ordered))
	for i, character := range ordered {
		ids[i] = character.Character
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	lockedHosts, err := roomdirectory.LockHosts(ctx, tx, `SELECT h.id FROM room_hosts h
		WHERE h.id = $1 OR h.id IN (SELECT r.host_id FROM hosted_seats s JOIN hosted_rooms r ON s.room_id = r.id
			WHERE s.character_id = ANY($2)) ORDER BY h.id FOR SHARE`, authority.HostID, ids)
	if err != nil {
		return err
	}
	var mode string
	var checkpointEnabled bool
	if err := tx.QueryRowContext(ctx, `SELECT r.mode_key, r.checkpoint_enabled`+roomdirectory.LiveRoom+
		` AND r.id = $1 AND h.id = $2 AND h.incarnation = $3 AND EXISTS (
			SELECT 1 FROM accounts a WHERE a.id = r.owner_id AND a.deletion_requested_at IS NULL) FOR SHARE OF r`,
		room, authority.HostID, authority.Incarnation).Scan(&mode, &checkpointEnabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return roomdirectory.ErrUnavailable
		}
		return err
	}
	for _, character := range ordered {
		var banned bool
		var generation int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(banned_until > clock_timestamp(), FALSE), room_access_generation FROM accounts
			WHERE id = $1 AND deletion_requested_at IS NULL FOR SHARE`, character.Account).Scan(&banned, &generation); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrForbidden
			}
			return err
		}
		if banned {
			return ErrForbidden
		}
		var session string
		if access := character.RoomAccess; checkpointEnabled && access != nil {
			session = access.Session
			if access.Generation != nil && *access.Generation != generation {
				return ErrForbidden
			}
			if err := LockSessionAccess(ctx, tx, character.Account, session); err != nil {
				return err
			}
		}
		var placed string
		err := tx.QueryRowContext(ctx, `SELECT room_id FROM hosted_seats WHERE character_id = $1 FOR UPDATE`, character.Character).Scan(&placed)
		if err == nil {
			if placed != room {
				// The directory sweeper can lag the lease deadline. Move the existing
				// unique seat only after its locked authoritative lease has expired.
				result, err := tx.ExecContext(ctx, `UPDATE hosted_seats s SET room_id = $1, access_generation = $4, access_session_id = NULLIF($5, '')
					FROM hosted_rooms r JOIN room_hosts h ON h.id = r.host_id
					WHERE s.character_id = $2 AND s.room_id = r.id AND h.id = ANY($3)
					AND h.lease_until <= clock_timestamp() AND NOT `+roomdirectory.RoomRetainsCheckpoint, room, character.Character, lockedHosts, generation, session)
				if err != nil {
					return err
				}
				changed, err := result.RowsAffected()
				if err != nil {
					return err
				}
				if changed != 1 {
					return ErrConflict
				}
			}
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO hosted_seats (character_id, room_id, access_generation, access_session_id)
			VALUES ($1, $2, $3, NULLIF($4, ''))`, character.Character, room, generation, session); err != nil {
			return seatWriteConflict(err)
		}
	}
	if err := RequireOpen(ctx, tx, mode); err != nil {
		return err
	}
	return tx.Commit()
}

func (r Seats) BannedAccounts(ctx context.Context, hostID string) (map[string]time.Time, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT DISTINCT a.id, a.banned_until FROM hosted_seats s
		JOIN hosted_rooms r ON r.id = s.room_id JOIN characters c ON c.id = s.character_id
		JOIN accounts a ON a.id = c.account_id WHERE r.host_id = $1 AND a.banned_until > statement_timestamp()`, hostID)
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

func (r Seats) Release(ctx context.Context, incarnation, room, character string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM hosted_seats s
		USING hosted_rooms r JOIN room_hosts h ON h.id = r.host_id
		WHERE r.id = s.room_id AND s.character_id = $1 AND r.id = $2 AND h.incarnation = $3 AND h.lease_until > clock_timestamp()`, character, room, incarnation)
	return err
}

func (r Seats) Contains(ctx context.Context, room, character string) (bool, error) {
	var id string
	err := r.db.QueryRowContext(ctx, `SELECT s.character_id FROM hosted_seats s JOIN hosted_rooms r ON r.id = s.room_id
		JOIN room_hosts h ON h.id = r.host_id WHERE s.character_id = $1 AND r.id = $2 AND h.lease_until > statement_timestamp() AND r.recovery_ready`,
		character, room).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (r Seats) Move(ctx context.Context, authority HostAuthority, character, from, to string) error {
	result, err := r.db.ExecContext(ctx, `UPDATE hosted_seats s SET room_id = dest.id
		FROM hosted_rooms src
		JOIN hosted_rooms dest ON dest.id = $1 AND dest.host_id = src.host_id
		JOIN room_hosts h ON h.id = src.host_id
		WHERE src.id = s.room_id AND s.character_id = $2 AND src.id = $3 AND h.id = $4 AND h.incarnation = $5
		AND h.lease_until > clock_timestamp()`, to, character, from, authority.HostID, authority.Incarnation)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil || changed == 1 {
		return err
	}
	// A previous UPDATE may have committed while its response was interrupted.
	held, err := r.Contains(ctx, to, character)
	if err != nil {
		return err
	}
	if !held {
		return ErrConflict
	}
	return nil
}

// LockSessionAccess checks a bound game login in the caller's seat
// transaction. A party grant without a login binding needs no session lock.
func LockSessionAccess(ctx context.Context, tx *sql.Tx, owner, session string) error {
	if session == "" {
		return nil
	}
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM auth_sessions WHERE id = $1 AND account_id = $2 AND scope = 'game'
		AND revoked_at IS NULL AND NOT room_access_revoked FOR SHARE`, session, owner).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUnauthorized
	}
	return err
}
