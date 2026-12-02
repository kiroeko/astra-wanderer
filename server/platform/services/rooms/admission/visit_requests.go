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
	MapKey      string    `json:"map_key,omitempty"`
	OwnerID     string    `json:"owner_id"`
	OwnerName   string    `json:"owner_name"`
	ApplicantID string    `json:"applicant_id"`
	Applicant   string    `json:"applicant"`
	RequestedAt time.Time `json:"requested_at"`
	VisitsOpen  bool      `json:"visits_open"`
}

const visitRequests = `SELECT w.id,r.map_key,o.id,o.display_name,a.id,a.display_name,r.requested_at,COALESCE(p.visits_open,false)
	FROM personal_world_visit_requests r JOIN world_states w ON w.id=r.world_id
	LEFT JOIN personal_world_visit_policies p ON p.world_id=r.world_id AND p.map_key=r.map_key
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
		if err := rows.Scan(&request.WorldID, &request.MapKey, &request.OwnerID, &request.OwnerName, &request.ApplicantID,
			&request.Applicant, &request.RequestedAt, &request.VisitsOpen); err != nil {
			return nil, err
		}
		requests = append(requests, request)
	}
	return requests, rows.Err()
}

func RequestVisitTx(ctx context.Context, tx *sql.Tx, world, applicant, mapKey string) error {
	var owner string
	var open bool
	var policy worlds.VisitPolicy
	if err := tx.QueryRowContext(ctx, `SELECT owner_id,visits_open,visit_policy FROM world_states
		WHERE id=$1 AND personal AND NOT temporary AND retired_at IS NULL FOR SHARE`, world).Scan(&owner, &open, &policy); err != nil {
		return err
	}
	if mapKey != "" {
		scoped, err := worlds.ReadMapVisitPolicy(ctx, tx, world, mapKey)
		if err != nil {
			return err
		}
		policy, open = scoped, scoped != worlds.VisitsClosed
	}
	if !open {
		return ErrVisitsClosed
	}
	if err := RequireEligibleVisitor(ctx, tx, owner, applicant, policy); err != nil {
		return err
	}
	if policy == worlds.FriendsMayVisit {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO personal_world_visit_requests(world_id,account_id,map_key)
		SELECT $1::varchar,$2::varchar,$3::varchar WHERE ($3<>'' OR NOT EXISTS (
			SELECT 1 FROM personal_world_visitors WHERE world_id=$1 AND account_id=$2))
		ON CONFLICT (world_id,account_id,map_key) DO UPDATE SET requested_at=statement_timestamp(),approved_until=NULL
		WHERE personal_world_visit_requests.approved_until<=statement_timestamp()`, world, applicant, mapKey)
	return err
}

func ResolveVisitTx(ctx context.Context, tx *sql.Tx, world, owner, applicant, mapKey string, allow bool) error {
	var open bool
	var policy worlds.VisitPolicy
	if err := tx.QueryRowContext(ctx, `SELECT visits_open,visit_policy FROM world_states
		WHERE id=$1 AND owner_id=$2 AND personal AND NOT temporary AND retired_at IS NULL FOR UPDATE`, world, owner).Scan(&open, &policy); err != nil {
		return err
	}
	if allow {
		if mapKey != "" {
			scoped, err := worlds.ReadMapVisitPolicy(ctx, tx, world, mapKey)
			if err != nil {
				return err
			}
			policy, open = scoped, scoped != worlds.VisitsClosed
		}
		if !open {
			return ErrVisitsClosed
		}
		if err := RequireEligibleVisitor(ctx, tx, owner, applicant, policy); err != nil {
			return err
		}
	}
	var account string
	if !allow {
		return tx.QueryRowContext(ctx, `DELETE FROM personal_world_visit_requests WHERE world_id=$1 AND account_id=$2 AND map_key=$3 RETURNING account_id`,
			world, applicant, mapKey).Scan(&account)
	}
	return tx.QueryRowContext(ctx, `UPDATE personal_world_visit_requests
		SET approved_until=COALESCE(approved_until,statement_timestamp()+INTERVAL '5 minutes')
		WHERE world_id=$1 AND account_id=$2 AND map_key=$3 AND (approved_until IS NULL OR approved_until>statement_timestamp()) RETURNING account_id`,
		world, applicant, mapKey).Scan(&account)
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
	if policy.RequiresFriendship() {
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

func CancelVisitRequest(ctx context.Context, db *sql.DB, world, account, mapKey string) error {
	_, err := db.ExecContext(ctx, `DELETE FROM personal_world_visit_requests WHERE world_id=$1 AND account_id=$2 AND map_key=$3`, world, account, mapKey)
	return err
}

// SetVisitPolicyTx ends current visits that the new preference disallows and
// removes their unused authorizations in the same transaction.
func SetVisitPolicyTx(ctx context.Context, tx *sql.Tx, world, owner string, policy worlds.VisitPolicy) ([]VisitDeparture, error) {
	previous, err := worlds.SetVisitPolicyTx(ctx, tx, world, owner, policy)
	if err != nil || previous == policy {
		return nil, err
	}
	if policy == worlds.VisitsClosed {
		return cancelGuestVisitsTx(ctx, tx, world, owner, "", false)
	}
	if previous == worlds.FriendsMayVisit {
		return cancelDirectVisitsTx(ctx, tx, world, owner, "")
	}
	if policy == worlds.FriendsMayVisit {
		if _, err := tx.ExecContext(ctx, `DELETE FROM personal_world_visit_requests
			WHERE world_id=$1 AND map_key='' AND approved_until IS NULL`, world); err != nil {
			return nil, err
		}
	}
	if policy.RequiresFriendship() {
		return cancelGuestVisitsTx(ctx, tx, world, owner, "", true)
	}
	return nil, nil
}

func cancelDirectVisitsTx(ctx context.Context, tx *sql.Tx, world, owner, mapKey string) ([]VisitDeparture, error) {
	rows, err := tx.QueryContext(ctx, `UPDATE personal_world_memberships m SET token='',updated_at=statement_timestamp()
		FROM characters c WHERE m.world_id=$1 AND m.visit_map=$2 AND c.id=m.character_id AND c.account_id<>$3
		AND m.direct_visit AND m.token<>'' RETURNING m.room_id,m.character_id,c.account_id`, world, mapKey, owner)
	if err != nil {
		return nil, err
	}
	return publishVisitDepartures(ctx, tx, rows)
}

// SetVisitsSuspendedTx applies a gameplay hold and invalidates any unconsumed
// guest authorizations already bound to a visit.
func SetVisitsSuspendedTx(ctx context.Context, tx *sql.Tx, world, owner string, suspended bool) error {
	if err := worlds.SetVisitsSuspendedTx(ctx, tx, world, owner, suspended); err != nil || !suspended {
		return err
	}
	_, err := cancelGuestVisitsTx(ctx, tx, world, owner, "", false)
	return err
}

func cancelGuestVisitsTx(ctx context.Context, tx *sql.Tx, world, owner, mapKey string, onlyNonFriends bool) ([]VisitDeparture, error) {
	requests := `DELETE FROM personal_world_visit_requests g WHERE g.world_id=$1 AND g.map_key=$2 AND g.approved_until IS NOT NULL`
	members := `UPDATE personal_world_memberships m SET token='',updated_at=statement_timestamp()
		FROM characters c WHERE m.world_id=$1 AND m.visit_map=$3 AND c.id=m.character_id AND c.account_id<>$2 AND m.token<>''`
	requestArgs := []any{world, mapKey}
	if onlyNonFriends {
		requests += ` AND NOT EXISTS (SELECT 1 FROM friendships f WHERE f.first_id=LEAST($3,g.account_id) AND f.second_id=GREATEST($3,g.account_id))`
		members += ` AND NOT EXISTS (SELECT 1 FROM friendships f WHERE f.first_id=LEAST($2,c.account_id) AND f.second_id=GREATEST($2,c.account_id))`
		requestArgs = append(requestArgs, owner)
	}
	if _, err := tx.ExecContext(ctx, requests, requestArgs...); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, members+` RETURNING m.room_id,m.character_id,c.account_id`, world, owner, mapKey)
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
