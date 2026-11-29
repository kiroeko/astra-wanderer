package scoreboards

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

// RegisterAccountParticipantTx admits an actual account to the set of
// subjects that game authorities can score. The account owns its visible name.
func RegisterAccountParticipantTx(ctx context.Context, tx *sql.Tx, accountID string) error {
	if !keys.Valid(accountID, 64) {
		return ErrInvalid
	}
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 AND deletion_requested_at IS NULL FOR SHARE`, accountID).Scan(&id)
	if isMissing(err) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO scoreboard_participants (id, account_id) VALUES ($1, $1)
		ON CONFLICT (id) DO UPDATE SET id = EXCLUDED.id
		WHERE scoreboard_participants.account_id = EXCLUDED.account_id AND scoreboard_participants.display_name IS NULL
		RETURNING id`, id).Scan(&id)
	if isMissing(err) {
		return ErrConflict
	}
	return err
}
