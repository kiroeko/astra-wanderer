package admission

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func SetMapVisitPolicyTx(ctx context.Context, tx *sql.Tx, world, owner, mapKey string, policy worlds.VisitPolicy) ([]VisitDeparture, error) {
	previous, err := worlds.SetMapVisitPolicyTx(ctx, tx, world, owner, mapKey, policy)
	if err != nil || previous == policy {
		return nil, err
	}
	if policy == worlds.VisitsClosed {
		return cancelGuestVisitsTx(ctx, tx, world, owner, mapKey, false)
	}
	if previous != worlds.FriendsMayVisit || policy != worlds.FriendsMayRequest {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `UPDATE personal_world_memberships m SET token='',updated_at=statement_timestamp()
		FROM characters c WHERE m.world_id=$1 AND m.visit_map=$2 AND c.id=m.character_id AND c.account_id<>$3
		AND m.visit_approved_until IS NULL AND m.token<>'' RETURNING m.room_id,m.character_id,c.account_id`, world, mapKey, owner)
	if err != nil {
		return nil, err
	}
	return publishVisitDepartures(ctx, tx, rows)
}

// SetMapEditorTx grants editing independently of the map's admission policy.
func SetMapEditorTx(ctx context.Context, tx *sql.Tx, world, owner, mapKey, account string, allow bool) error {
	var id string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM world_states WHERE id=$1 AND owner_id=$2 AND personal
		AND NOT temporary AND retired_at IS NULL FOR UPDATE`, world, owner).Scan(&id); err != nil {
		return err
	}
	if allow {
		if err := RequireEligibleVisitor(ctx, tx, owner, account, worlds.FriendsMayRequest); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO personal_world_map_editors(world_id,map_key,account_id)
			VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, world, mapKey, account)
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM personal_world_map_editors WHERE world_id=$1 AND map_key=$2 AND account_id=$3`,
		world, mapKey, account)
	return err
}

// RevokeMapFriendVisitsTx is called in the transaction ending the friendship.
func RevokeMapFriendVisitsTx(ctx context.Context, tx *sql.Tx, left, right string) error {
	// Order with admission and policy changes for both owners.
	if _, err := tx.ExecContext(ctx, `SELECT id FROM world_states WHERE owner_id IN ($1,$2) AND personal AND NOT temporary
		AND retired_at IS NULL ORDER BY id FOR UPDATE`, left, right); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM personal_world_visit_requests g USING world_states w
		WHERE g.world_id=w.id AND g.map_key<>'' AND (w.owner_id,g.account_id) IN (($1,$2),($2,$1))`, left, right); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM personal_world_map_editors e USING world_states w
		WHERE e.world_id=w.id AND (w.owner_id,e.account_id) IN (($1,$2),($2,$1))`, left, right); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `UPDATE personal_world_memberships m SET token='',updated_at=statement_timestamp()
		FROM characters c, world_states w WHERE m.world_id=w.id AND m.character_id=c.id AND m.visit_map<>''
		AND m.token<>'' AND (w.owner_id,c.account_id) IN (($1,$2),($2,$1))
		RETURNING m.room_id,m.character_id,c.account_id`, left, right)
	if err != nil {
		return err
	}
	_, err = publishVisitDepartures(ctx, tx, rows)
	return err
}
