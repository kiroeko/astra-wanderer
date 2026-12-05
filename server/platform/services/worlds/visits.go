package worlds

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

// MemberAccess describes a verified seat in a saved world. VisitHandle
// identifies one scoped guest visit and is kept inside the write transaction.
type MemberAccess struct {
	CanEdit     bool
	VisitHandle string
}

type VisitPolicy string

const (
	AnyoneMayRequest  VisitPolicy = "anyone_request"
	FriendsMayRequest VisitPolicy = "friends_request"
	FriendsMayVisit   VisitPolicy = "friends_open"
	VisitsClosed      VisitPolicy = "closed"
)

func (p VisitPolicy) Valid() bool {
	return p == AnyoneMayRequest || p.ValidForMap()
}

func (p VisitPolicy) ValidForMap() bool {
	return p.RequiresFriendship() || p == VisitsClosed
}

func (p VisitPolicy) RequiresFriendship() bool {
	return p == FriendsMayVisit || p == FriendsMayRequest
}

func ReadMapEditPermission(ctx context.Context, db StateReader, world, account, mapKey string) (bool, error) {
	var allowed bool
	err := db.QueryRowContext(ctx, `SELECT owner_id=$2 OR EXISTS (SELECT 1 FROM personal_world_map_editors e
		WHERE e.world_id=$1 AND e.account_id=$2 AND e.map_key=$3) FROM world_states WHERE id=$1`,
		world, account, mapKey).Scan(&allowed)
	return allowed, err
}

func ReadMapVisitPolicy(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, world, mapKey string) (VisitPolicy, error) {
	var policy VisitPolicy
	err := db.QueryRowContext(ctx, `SELECT COALESCE((SELECT visit_policy FROM personal_world_map_visits
		WHERE world_id=$1 AND map_key=$2),'closed')`, world, mapKey).Scan(&policy)
	return policy, err
}

// SetMapVisitPolicyTx locks the owning world before changing one map's policy.
func SetMapVisitPolicyTx(ctx context.Context, tx *sql.Tx, world, owner, mapKey string, policy VisitPolicy) (VisitPolicy, error) {
	if mapKey == "" || !policy.ValidForMap() {
		return "", postgres.ErrInvalid
	}
	var id string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM world_states WHERE id=$1 AND owner_id=$2 AND personal
		AND NOT temporary AND retired_at IS NULL FOR UPDATE`, world, owner).Scan(&id); err != nil {
		return "", err
	}
	previous, err := ReadMapVisitPolicy(ctx, tx, world, mapKey)
	if err != nil || previous == policy {
		return previous, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO personal_world_map_visits (world_id,map_key,visit_policy)
		VALUES($1,$2,$3) ON CONFLICT (world_id,map_key) DO UPDATE SET visit_policy=EXCLUDED.visit_policy`, world, mapKey, policy)
	return previous, err
}

// SetVisitPolicyTx locks the permanent world and changes its entry policy.
// Admission can revoke issued visits in the same transaction.
func SetVisitPolicyTx(ctx context.Context, tx *sql.Tx, world, owner string, policy VisitPolicy) (VisitPolicy, error) {
	if !policy.Valid() {
		return "", postgres.ErrInvalid
	}
	var previous VisitPolicy
	err := tx.QueryRowContext(ctx, `SELECT visit_policy FROM world_states
		WHERE id=$1 AND owner_id=$2 AND personal AND NOT temporary AND retired_at IS NULL FOR UPDATE`, world, owner).Scan(&previous)
	if err != nil || previous == policy {
		return previous, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE world_states SET visit_policy=$2 WHERE id=$1`, world, policy)
	return previous, err
}

func ConfigureVisitUnlockTx(ctx context.Context, tx *sql.Tx, world, owner string, policy VisitPolicy) error {
	if !policy.Valid() {
		return postgres.ErrInvalid
	}
	result, err := tx.ExecContext(ctx, `UPDATE world_states SET visits_locked=TRUE,visit_policy=$3
		WHERE id=$1 AND owner_id=$2 AND personal AND NOT temporary AND retired_at IS NULL`, world, owner, policy)
	return postgres.ChangedRevision(result, err)
}

func UnlockOwnerVisitsTx(ctx context.Context, tx *sql.Tx, owner string) error {
	_, err := tx.ExecContext(ctx, `UPDATE world_states SET visits_locked=FALSE
		WHERE owner_id=$1 AND visits_locked AND personal AND NOT temporary AND retired_at IS NULL`, owner)
	return err
}

func VisitPolicyLockedTx(ctx context.Context, tx *sql.Tx, world, owner string) (bool, error) {
	var locked bool
	err := tx.QueryRowContext(ctx, `SELECT visits_locked FROM world_states WHERE id=$1 AND owner_id=$2 FOR UPDATE`, world, owner).Scan(&locked)
	return locked, err
}

// SetVisitsSuspendedTx changes a gameplay hold without overwriting the
// owner's saved preference. The caller coordinates guest revocations.
func SetVisitsSuspendedTx(ctx context.Context, tx *sql.Tx, world, owner string, suspended bool) error {
	var id string
	return tx.QueryRowContext(ctx, `UPDATE world_states SET visits_suspended=$3
		WHERE id=$1 AND owner_id=$2 AND personal AND NOT temporary AND retired_at IS NULL
		RETURNING id`, world, owner, suspended).Scan(&id)
}
