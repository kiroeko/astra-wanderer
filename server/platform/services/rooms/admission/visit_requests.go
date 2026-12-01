package admission

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/accesschanges"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

var ErrVisitsClosed = errors.New("world visits are closed")

type VisitRequest struct {
	WorldID     string    `json:"world_id"`
	OwnerID     string    `json:"owner_id"`
	OwnerName   string    `json:"owner_name"`
	ApplicantID string    `json:"applicant_id"`
	Applicant   string    `json:"applicant"`
	RequestedAt time.Time `json:"requested_at"`
	VisitsOpen  bool      `json:"visits_open"`
}

const visitRequests = `SELECT w.id,o.id,o.display_name,a.id,a.display_name,r.requested_at,w.visits_open
	FROM personal_world_visit_requests r JOIN world_states w ON w.id=r.world_id
	JOIN accounts o ON o.id=w.owner_id JOIN accounts a ON a.id=r.account_id
	WHERE (o.id=$1 OR a.id=$1) AND w.retired_at IS NULL AND o.deletion_requested_at IS NULL AND a.deletion_requested_at IS NULL
	AND r.approved_until IS NULL`

func VisitRequests(ctx context.Context, db *sql.DB, account string) ([]VisitRequest, error) {
	rows, err := db.QueryContext(ctx, visitRequests+` ORDER BY r.requested_at DESC,w.id,a.id LIMIT 128`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	requests := make([]VisitRequest, 0)
	for rows.Next() {
		var request VisitRequest
		if err := rows.Scan(&request.WorldID, &request.OwnerID, &request.OwnerName, &request.ApplicantID,
			&request.Applicant, &request.RequestedAt, &request.VisitsOpen); err != nil {
			return nil, err
		}
		requests = append(requests, request)
	}
	return requests, rows.Err()
}

func RequestVisitTx(ctx context.Context, tx *sql.Tx, world, applicant string) error {
	var owner string
	var open bool
	if err := tx.QueryRowContext(ctx, `SELECT owner_id,visits_open FROM world_states
		WHERE id=$1 AND personal AND NOT temporary AND retired_at IS NULL FOR SHARE`, world).Scan(&owner, &open); err != nil {
		return err
	}
	if !open {
		return ErrVisitsClosed
	}
	if err := checkVisitParticipants(ctx, tx, owner, applicant); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO personal_world_visit_requests(world_id,account_id)
		SELECT $1::varchar,$2::varchar WHERE NOT EXISTS (SELECT 1 FROM personal_world_visitors WHERE world_id=$1 AND account_id=$2)
		ON CONFLICT (world_id,account_id) DO UPDATE SET requested_at=statement_timestamp(),approved_until=NULL
		WHERE personal_world_visit_requests.approved_until<=statement_timestamp()`, world, applicant)
	return err
}

func ResolveVisitTx(ctx context.Context, tx *sql.Tx, world, owner, applicant string, allow bool) error {
	var open bool
	if err := tx.QueryRowContext(ctx, `SELECT visits_open FROM world_states
		WHERE id=$1 AND owner_id=$2 AND personal AND NOT temporary AND retired_at IS NULL FOR UPDATE`, world, owner).Scan(&open); err != nil {
		return err
	}
	if allow {
		if !open {
			return ErrVisitsClosed
		}
		if err := checkVisitParticipants(ctx, tx, owner, applicant); err != nil {
			return err
		}
	}
	var account string
	if !allow {
		return tx.QueryRowContext(ctx, `DELETE FROM personal_world_visit_requests WHERE world_id=$1 AND account_id=$2 RETURNING account_id`,
			world, applicant).Scan(&account)
	}
	return tx.QueryRowContext(ctx, `UPDATE personal_world_visit_requests
		SET approved_until=COALESCE(approved_until,statement_timestamp()+INTERVAL '5 minutes')
		WHERE world_id=$1 AND account_id=$2 AND (approved_until IS NULL OR approved_until>statement_timestamp()) RETURNING account_id`,
		world, applicant).Scan(&account)
}

func checkVisitParticipants(ctx context.Context, tx *sql.Tx, owner, applicant string) error {
	if owner == applicant {
		return ErrForbidden
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT (
		(SELECT count(*) FROM accounts WHERE id IN ($1,$2) AND deletion_requested_at IS NULL
			AND (banned_until IS NULL OR banned_until<=statement_timestamp()))=2
		AND NOT EXISTS(SELECT 1 FROM account_blocks WHERE (blocker_id,target_id) IN (($1,$2),($2,$1))))`, owner, applicant).Scan(&allowed)
	if err == nil && !allowed {
		return ErrForbidden
	}
	return err
}

func CancelVisitRequest(ctx context.Context, db *sql.DB, world, account string) error {
	_, err := db.ExecContext(ctx, `DELETE FROM personal_world_visit_requests WHERE world_id=$1 AND account_id=$2`, world, account)
	return err
}

// SetVisitsOpenTx keeps prior grants, but closing a world ends current visitor
// sessions and invalidates unused reservations for the same world.
func SetVisitsOpenTx(ctx context.Context, tx *sql.Tx, world, owner string, open bool) ([]VisitDeparture, error) {
	if err := worlds.SetVisitsOpenTx(ctx, tx, world, owner, open); err != nil || open {
		return nil, err
	}
	return cancelGuestVisitsTx(ctx, tx, world, owner)
}

// SetVisitsSuspendedTx applies a gameplay hold and invalidates any unconsumed
// guest authorizations already bound to a visit.
func SetVisitsSuspendedTx(ctx context.Context, tx *sql.Tx, world, owner string, suspended bool) error {
	if err := worlds.SetVisitsSuspendedTx(ctx, tx, world, owner, suspended); err != nil || !suspended {
		return err
	}
	_, err := cancelGuestVisitsTx(ctx, tx, world, owner)
	return err
}

func cancelGuestVisitsTx(ctx context.Context, tx *sql.Tx, world, owner string) ([]VisitDeparture, error) {
	if _, err := tx.ExecContext(ctx, `DELETE FROM personal_world_visit_requests WHERE world_id=$1 AND approved_until IS NOT NULL`, world); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `UPDATE personal_world_memberships m SET token='',updated_at=statement_timestamp()
		FROM characters c WHERE m.world_id=$1 AND c.id=m.character_id AND c.account_id<>$2 AND m.token<>''
		RETURNING m.room_id,m.character_id,c.account_id`, world, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var departures []VisitDeparture
	accounts := make(map[string]bool)
	for rows.Next() {
		var departure VisitDeparture
		var account string
		if err := rows.Scan(&departure.Room, &departure.Character, &account); err != nil {
			return nil, err
		}
		departures = append(departures, departure)
		accounts[account] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, account := range slices.Sorted(maps.Keys(accounts)) {
		if err := accesschanges.RecordTx(ctx, tx, account); err != nil {
			return nil, err
		}
	}
	return departures, nil
}
