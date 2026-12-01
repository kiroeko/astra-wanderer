package worlds

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

type VisitPolicy string

const (
	AnyoneMayRequest  VisitPolicy = "anyone_request"
	FriendsMayRequest VisitPolicy = "friends_request"
	VisitsClosed      VisitPolicy = "closed"
)

func (p VisitPolicy) Valid() bool {
	return p == AnyoneMayRequest || p == FriendsMayRequest || p == VisitsClosed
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

// SetVisitsSuspendedTx changes a gameplay hold without overwriting the
// owner's saved preference. The caller coordinates guest revocations.
func SetVisitsSuspendedTx(ctx context.Context, tx *sql.Tx, world, owner string, suspended bool) error {
	var id string
	return tx.QueryRowContext(ctx, `UPDATE world_states SET visits_suspended=$3
		WHERE id=$1 AND owner_id=$2 AND personal AND NOT temporary AND retired_at IS NULL
		RETURNING id`, world, owner, suspended).Scan(&id)
}
