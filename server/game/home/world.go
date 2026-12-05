package home

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func OpenWorldTx(ctx context.Context, tx *sql.Tx, owner, mode string) (worlds.Snapshot, error) {
	home, err := worlds.OpenTx(ctx, tx, owner, mode, true, []byte("{}"))
	if err != nil {
		return worlds.Snapshot{}, worlds.StateError(err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO player_home_worlds (world_id) VALUES ($1) ON CONFLICT DO NOTHING`, home.ID)
	return home, err
}
