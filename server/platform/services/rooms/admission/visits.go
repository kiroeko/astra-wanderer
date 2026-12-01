package admission

import (
	"context"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/accesschanges"
)

type VisitDeparture struct{ Room, Character string }

// CancelVisitTx clears a player's visit and publishes the changed access.
func CancelVisitTx(ctx context.Context, tx *sql.Tx, world, character, account, session string) (VisitDeparture, error) {
	var departure VisitDeparture
	err := tx.QueryRowContext(ctx, `UPDATE personal_world_memberships m SET token='',updated_at=statement_timestamp()
		FROM characters c WHERE m.character_id=$1 AND m.world_id=$2 AND m.session_id=$3 AND c.id=m.character_id AND c.account_id=$4
		RETURNING m.room_id,m.character_id`, character, world, session, account).Scan(&departure.Room, &departure.Character)
	if errors.Is(err, sql.ErrNoRows) {
		return VisitDeparture{}, nil
	}
	if err != nil {
		return VisitDeparture{}, err
	}
	return departure, accesschanges.RecordTx(ctx, tx, account)
}

// SetVisitorTx updates one owner's world access list. A nil edit revokes access
// and cancels active visits before the hosts see the new revision.
func SetVisitorTx(ctx context.Context, tx *sql.Tx, world, owner, visitor string, edit *bool) ([]VisitDeparture, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM world_states
		WHERE id=$1 AND owner_id=$2 AND personal AND NOT temporary AND retired_at IS NULL FOR UPDATE`, world, owner).Scan(&id)
	if err != nil {
		return nil, err
	}
	if edit != nil {
		if err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id=$1 AND deletion_requested_at IS NULL`, visitor).Scan(&id); err != nil {
			return nil, err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO personal_world_visitors(world_id,account_id,can_edit)
			VALUES($1,$2,$3) ON CONFLICT(world_id,account_id) DO UPDATE SET can_edit=EXCLUDED.can_edit`, world, visitor, *edit)
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM personal_world_visitors WHERE world_id=$1 AND account_id=$2`, world, visitor); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `UPDATE personal_world_memberships m SET token='',updated_at=statement_timestamp()
		FROM characters c WHERE m.world_id=$1 AND c.id=m.character_id AND c.account_id=$2
		RETURNING m.room_id,m.character_id`, world, visitor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var departures []VisitDeparture
	for rows.Next() {
		var departure VisitDeparture
		if err := rows.Scan(&departure.Room, &departure.Character); err != nil {
			return nil, err
		}
		departures = append(departures, departure)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return departures, accesschanges.RecordTx(ctx, tx, visitor)
}
