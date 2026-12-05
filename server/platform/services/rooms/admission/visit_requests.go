package admission

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/relationships"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/accesschanges"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

var ErrVisitsClosed = errors.New("world visits are closed")
var ErrVisitRequestPending = errors.New("the owner already has an open visit request")

type VisitRequest struct {
	WorldID     string     `json:"world_id"`
	MapKey      string     `json:"map_key,omitempty"`
	OwnerID     string     `json:"owner_id"`
	OwnerName   string     `json:"owner_name"`
	ApplicantID string     `json:"applicant_id"`
	Applicant   string     `json:"applicant"`
	RequestedAt time.Time  `json:"requested_at"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	VisitsOpen  bool       `json:"visits_open"`
}

const visitRequests = `SELECT w.id,r.map_key,o.id,o.display_name,a.id,a.display_name,r.requested_at,r.approval_deadline,COALESCE(p.visits_open,false)
	FROM personal_world_visit_requests r JOIN world_states w ON w.id=r.world_id
	LEFT JOIN personal_world_visit_policies p ON p.world_id=r.world_id AND p.map_key=r.map_key
	JOIN accounts o ON o.id=w.owner_id JOIN accounts a ON a.id=r.account_id
	WHERE (o.id=$1 OR a.id=$1) AND w.retired_at IS NULL AND o.deletion_requested_at IS NULL AND a.deletion_requested_at IS NULL
	AND r.approved_until IS NULL AND (r.approval_deadline IS NULL OR r.approval_deadline>statement_timestamp())`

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
			&request.Applicant, &request.RequestedAt, &request.ExpiresAt, &request.VisitsOpen); err != nil {
			return nil, err
		}
		requests = append(requests, request)
	}
	return requests, rows.Err()
}

func RequestVisitTx(ctx context.Context, tx *sql.Tx, world, applicant, mapKey string) error {
	return requestVisitTx(ctx, tx, world, applicant, mapKey, "", 0)
}

func RequestTimedVisitTx(ctx context.Context, tx *sql.Tx, world, applicant, session string, replyWindow time.Duration) error {
	if replyWindow.Microseconds() <= 0 {
		return postgres.ErrInvalid
	}
	return requestVisitTx(ctx, tx, world, applicant, "", session, replyWindow.Microseconds())
}

func requestVisitTx(ctx context.Context, tx *sql.Tx, world, applicant, mapKey, session string, replyMicros int64) error {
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
	if replyMicros != 0 {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('visit-approval/'||$1,0))`, owner); err != nil {
			return err
		}
		var pendingWorld, pendingApplicant string
		err := tx.QueryRowContext(ctx, `SELECT r.world_id,r.account_id FROM personal_world_visit_requests r
			JOIN world_states w ON w.id=r.world_id WHERE w.owner_id=$1 AND r.map_key='' AND r.approved_until IS NULL
			AND r.approval_deadline>statement_timestamp() LIMIT 1`, owner).Scan(&pendingWorld, &pendingApplicant)
		if err == nil {
			if pendingApplicant == applicant && pendingWorld == world {
				return nil
			}
			return ErrVisitRequestPending
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO personal_world_visit_requests(world_id,account_id,map_key,approval_deadline,applicant_session)
		SELECT $1::varchar,$2::varchar,$3::varchar,
			CASE WHEN $4::bigint>0 THEN statement_timestamp()+$4::bigint*interval '1 microsecond' END,NULLIF($5,'')
		WHERE ($3<>'' OR NOT EXISTS (
			SELECT 1 FROM personal_world_visitors WHERE world_id=$1 AND account_id=$2))
		ON CONFLICT (world_id,account_id,map_key) DO UPDATE SET requested_at=statement_timestamp(),
			approval_deadline=EXCLUDED.approval_deadline,applicant_session=EXCLUDED.applicant_session,approved_until=NULL
		WHERE personal_world_visit_requests.approved_until<=statement_timestamp() OR
			personal_world_visit_requests.approved_until IS NULL AND personal_world_visit_requests.approval_deadline<=statement_timestamp()`, world, applicant, mapKey, replyMicros, session)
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
		return tx.QueryRowContext(ctx, `DELETE FROM personal_world_visit_requests WHERE world_id=$1 AND account_id=$2 AND map_key=$3
			AND (approval_deadline IS NULL OR approval_deadline>statement_timestamp() OR approved_until>statement_timestamp()) RETURNING account_id`,
			world, applicant, mapKey).Scan(&account)
	}
	return tx.QueryRowContext(ctx, `UPDATE personal_world_visit_requests
		SET approved_until=COALESCE(approved_until,statement_timestamp()+INTERVAL '5 minutes')
		WHERE world_id=$1 AND account_id=$2 AND map_key=$3 AND (approved_until>statement_timestamp() OR
			approved_until IS NULL AND (approval_deadline IS NULL OR approval_deadline>statement_timestamp())) RETURNING account_id`,
		world, applicant, mapKey).Scan(&account)
}

func ApprovedVisitSessionTx(ctx context.Context, tx *sql.Tx, world, applicant string) (string, error) {
	var session string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(applicant_session,'') FROM personal_world_visit_requests
		WHERE world_id=$1 AND account_id=$2 AND map_key='' AND approved_until>statement_timestamp()`, world, applicant).Scan(&session)
	if err == nil && session == "" {
		return "", ErrForbidden
	}
	return session, err
}

func RequireNewVisitTx(ctx context.Context, tx *sql.Tx, world, applicant, session string) error {
	return RequireVisitEntryTx(ctx, tx, world, applicant, session, "")
}

// RequireVisitEntryTx verifies a fresh visit before the application releases
// the source seat. Admission consumes the same scoped approval on entry.
func RequireVisitEntryTx(ctx context.Context, tx *sql.Tx, world, applicant, session, scope string) error {
	var owner string
	var open, approved bool
	var policy worlds.VisitPolicy
	err := tx.QueryRowContext(ctx, `SELECT w.owner_id,w.visits_open,w.visit_policy,EXISTS (
		SELECT 1 FROM personal_world_visit_requests q WHERE q.world_id=w.id AND q.account_id=$2
		AND q.map_key=$4 AND (q.applicant_session=$3 OR $4<>'' AND q.applicant_session IS NULL)
		AND q.approved_until>statement_timestamp())
		FROM world_states w WHERE w.id=$1 AND w.personal AND NOT w.temporary AND w.retired_at IS NULL FOR SHARE OF w`,
		world, applicant, session, scope).Scan(&owner, &open, &policy, &approved)
	if err != nil {
		return err
	}
	if scope != "" {
		policy, err = worlds.ReadMapVisitPolicy(ctx, tx, world, scope)
		if err != nil {
			return err
		}
		open = policy != worlds.VisitsClosed
	}
	if !open {
		return ErrVisitsClosed
	}
	if err := RequireEligibleVisitor(ctx, tx, owner, applicant, policy); err != nil {
		return err
	}
	if !approved && policy != worlds.FriendsMayVisit {
		return ErrForbidden
	}
	return nil
}

// AuthorizeConfirmedVisitTx records the host's approval after the gameplay
// coordinator has verified an accepted invitation. Current policy still applies.
func AuthorizeConfirmedVisitTx(ctx context.Context, tx *sql.Tx, world, owner, account, session string) error {
	var policy worlds.VisitPolicy
	var open bool
	if err := tx.QueryRowContext(ctx, `SELECT visits_open,visit_policy FROM world_states
		WHERE id=$1 AND owner_id=$2 AND personal AND NOT temporary FOR SHARE`, world, owner).Scan(&open, &policy); err != nil {
		return err
	}
	if !open {
		return ErrVisitsClosed
	}
	if err := RequireEligibleVisitor(ctx, tx, owner, account, policy); err != nil || policy == worlds.FriendsMayVisit {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO personal_world_visit_requests(world_id,account_id,map_key,applicant_session,approved_until)
		VALUES($1,$2,'',$3,statement_timestamp()+interval '90 seconds')
		ON CONFLICT(world_id,account_id,map_key) DO UPDATE SET applicant_session=EXCLUDED.applicant_session,
		approved_until=EXCLUDED.approved_until`, world, account, session)
	return err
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

// SetVisitPolicyTx updates fresh admission and clears unused authorizations
// that the new preference disallows. Entered seats retain their current visit.
func SetVisitPolicyTx(ctx context.Context, tx *sql.Tx, world, owner string, policy worlds.VisitPolicy) ([]VisitDeparture, error) {
	previous, err := worlds.SetVisitPolicyTx(ctx, tx, world, owner, policy)
	if err != nil || previous == policy {
		return nil, err
	}
	if policy == worlds.VisitsClosed {
		return cancelGuestVisitsTx(ctx, tx, world, owner, "", false, true)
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
		return cancelGuestVisitsTx(ctx, tx, world, owner, "", true, true)
	}
	return nil, nil
}

func cancelDirectVisitsTx(ctx context.Context, tx *sql.Tx, world, owner, mapKey string) ([]VisitDeparture, error) {
	rows, err := tx.QueryContext(ctx, `UPDATE personal_world_memberships m SET token='',updated_at=statement_timestamp()
		FROM characters c WHERE m.world_id=$1 AND m.visit_map=$2 AND c.id=m.character_id AND c.account_id<>$3
		AND m.direct_visit AND m.token<>'' AND m.entered_at IS NULL
		RETURNING m.room_id,m.character_id,c.account_id`, world, mapKey, owner)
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
	_, err := cancelGuestVisitsTx(ctx, tx, world, owner, "", false, false)
	return err
}

func cancelGuestVisitsTx(ctx context.Context, tx *sql.Tx, world, owner, mapKey string, onlyNonFriends, keepEntered bool) ([]VisitDeparture, error) {
	requests := `DELETE FROM personal_world_visit_requests g WHERE g.world_id=$1 AND g.map_key=$2 AND g.approved_until IS NOT NULL`
	members := `UPDATE personal_world_memberships m SET token='',updated_at=statement_timestamp()
		FROM characters c WHERE m.world_id=$1 AND m.visit_map=$3 AND c.id=m.character_id AND c.account_id<>$2 AND m.token<>''`
	if keepEntered {
		members += ` AND m.entered_at IS NULL`
	}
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
