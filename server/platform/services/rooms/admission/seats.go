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
	ErrUnauthorized = roomdirectory.ErrUnauthorized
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

// ReservationPreparation lets an application fence work done before the room
// can claim a seat. Complete runs with the durable seat write.
type ReservationPreparation struct {
	Complete func(context.Context, *sql.Tx) error
	Release  func()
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
	return r.ClaimPrepared(ctx, authority, room, members, nil)
}

func (r Seats) ClaimPrepared(ctx context.Context, authority HostAuthority, room string, members []Member,
	complete func(context.Context, *sql.Tx) error) error {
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
	lockedHosts, err := roomdirectory.LockSeatHostsTx(ctx, tx, authority.HostID, ids)
	if err != nil {
		return err
	}
	mode, _, err := roomdirectory.LockSeatRoomTx(ctx, tx, room, authority.HostID, authority.Incarnation)
	if err != nil {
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
		if access := character.RoomAccess; access != nil {
			session = access.Session
			if access.Generation != nil && *access.Generation != generation {
				return ErrForbidden
			}
			if err := roomdirectory.LockSessionAccessTx(ctx, tx, character.Account, session); err != nil {
				return err
			}
		}
		var placed string
		err := tx.QueryRowContext(ctx, `SELECT room_id FROM hosted_seats WHERE character_id = $1 FOR UPDATE`, character.Character).Scan(&placed)
		if err == nil {
			if placed != room {
				// The directory sweeper can lag the lease deadline. Move the existing
				// unique seat only after its locked authoritative lease has expired.
				moved, err := roomdirectory.MoveExpiredSeatTx(ctx, tx, room, character.Character, lockedHosts, generation, session)
				if err != nil {
					return err
				}
				if !moved {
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
	if complete != nil {
		if err := complete(ctx, tx); err != nil {
			return err
		}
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
