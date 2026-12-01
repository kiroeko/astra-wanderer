package admission

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/relationships"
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
	var policy worlds.VisitPolicy
	if err := tx.QueryRowContext(ctx, `SELECT owner_id,visits_open,visit_policy FROM world_states
		WHERE id=$1 AND personal AND NOT temporary AND retired_at IS NULL FOR SHARE`, world).Scan(&owner, &open, &policy); err != nil {
		return err
	}
	if !open {
		return ErrVisitsClosed
	}
	if err := RequireEligibleVisitor(ctx, tx, owner, applicant, policy); err != nil {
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
	var policy worlds.VisitPolicy
	if err := tx.QueryRowContext(ctx, `SELECT visits_open,visit_policy FROM world_states
		WHERE id=$1 AND owner_id=$2 AND personal AND NOT temporary AND retired_at IS NULL FOR UPDATE`, world, owner).Scan(&open, &policy); err != nil {
		return err
	}
	if allow {
		if !open {
			return ErrVisitsClosed
		}
		if err := RequireEligibleVisitor(ctx, tx, owner, applicant, policy); err != nil {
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

// RequireEligibleVisitor is shared by requesting, approving and redeeming a visit.
func RequireEligibleVisitor(ctx context.Context, tx *sql.Tx, owner, applicant string, policy worlds.VisitPolicy) error {
	if owner == applicant || policy == worlds.VisitsClosed || !policy.Valid() {
		return ErrForbidden
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT (
		(SELECT count(*) FROM accounts WHERE id IN ($1,$2) AND deletion_requested_at IS NULL
			AND (banned_until IS NULL OR banned_until<=statement_timestamp()))=2
		AND NOT EXISTS(SELECT 1 FROM account_blocks WHERE (blocker_id,target_id) IN (($1,$2),($2,$1))))`, owner, applicant).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrForbidden
	}
	if policy == worlds.FriendsMayRequest {
		friend, err := relationships.IsFriend(ctx, tx, owner, applicant)
		if err != nil {
			return err
		}
		if !friend {
			return ErrForbidden
		}
	}
	return nil
}

func CancelVisitRequest(ctx context.Context, db *sql.DB, world, account string) error {
	_, err := db.ExecContext(ctx, `DELETE FROM personal_world_visit_requests WHERE world_id=$1 AND account_id=$2`, world, account)
	return err
}

// SetVisitPolicyTx ends current visits that the new preference disallows and
// removes their unused authorizations in the same transaction.
func SetVisitPolicyTx(ctx context.Context, tx *sql.Tx, world, owner string, policy worlds.VisitPolicy) ([]VisitDeparture, error) {
	previous, err := worlds.SetVisitPolicyTx(ctx, tx, world, owner, policy)
	if err != nil || previous == policy || policy == worlds.AnyoneMayRequest {
		return nil, err
	}
	return cancelGuestVisitsTx(ctx, tx, world, owner, policy == worlds.FriendsMayRequest)
}

// SetVisitsSuspendedTx applies a gameplay hold and invalidates any unconsumed
// guest authorizations already bound to a visit.
func SetVisitsSuspendedTx(ctx context.Context, tx *sql.Tx, world, owner string, suspended bool) error {
	if err := worlds.SetVisitsSuspendedTx(ctx, tx, world, owner, suspended); err != nil || !suspended {
		return err
	}
	_, err := cancelGuestVisitsTx(ctx, tx, world, owner, false)
	return err
}

func cancelGuestVisitsTx(ctx context.Context, tx *sql.Tx, world, owner string, onlyNonFriends bool) ([]VisitDeparture, error) {
	requests := `DELETE FROM personal_world_visit_requests g WHERE g.world_id=$1 AND g.approved_until IS NOT NULL`
	members := `UPDATE personal_world_memberships m SET token='',updated_at=statement_timestamp()
		FROM characters c WHERE m.world_id=$1 AND c.id=m.character_id AND c.account_id<>$2 AND m.token<>''`
	requestArgs := []any{world}
	if onlyNonFriends {
		requests += ` AND NOT EXISTS (SELECT 1 FROM friendships f WHERE f.first_id=LEAST($2,g.account_id) AND f.second_id=GREATEST($2,g.account_id))`
		members += ` AND NOT EXISTS (SELECT 1 FROM friendships f WHERE f.first_id=LEAST($2,c.account_id) AND f.second_id=GREATEST($2,c.account_id))`
		requestArgs = append(requestArgs, owner)
	}
	if _, err := tx.ExecContext(ctx, requests, requestArgs...); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, members+` RETURNING m.room_id,m.character_id,c.account_id`, world, owner)
	if err != nil {
		return nil, err
	}
	return publishVisitDepartures(ctx, tx, rows)
}

func publishVisitDepartures(ctx context.Context, tx *sql.Tx, rows *sql.Rows) ([]VisitDeparture, error) {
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
