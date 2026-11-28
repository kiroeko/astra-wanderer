package game

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"

	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/pressly/goose/v3"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Migrate installs the game-owned tables after the platform schema.
func Migrate(ctx context.Context, store *backend.Store) error {
	return store.WithSchemaLock(ctx, func() error {
		files, err := fs.Sub(migrations, "migrations")
		if err != nil {
			return err
		}
		provider, err := goose.NewProvider(goose.DialectMySQL, store.DB(), files, goose.WithTableName("game_schema_version"))
		if err != nil {
			return err
		}
		if _, err := provider.Up(ctx); err != nil {
			return fmt.Errorf("apply game schema: %w", err)
		}
		return CheckSchema(ctx, store)
	})
}

// CheckSchema can run under a read-only provisioning policy at startup.
func CheckSchema(ctx context.Context, store *backend.Store) error {
	var version sql.NullInt64
	if err := store.DB().QueryRowContext(ctx, "SELECT MAX(version_id) FROM game_schema_version WHERE is_applied = TRUE").Scan(&version); err != nil {
		return fmt.Errorf("check game schema, run the migrate command first: %w", err)
	}
	if !version.Valid || version.Int64 != 1 {
		return fmt.Errorf("game schema version %v, expected 1", version)
	}
	for _, table := range []struct{ name, columns string }{
		{"exploration_drops", "id, room_id, map_key, character_id, position_x, position_z, item_key, quantity, experience, expires_at, claimed_at"},
		{"farm_actions", "id, world_id, character_id, request_id, operation, plot, revision"},
	} {
		rows, err := store.DB().QueryContext(ctx, "SELECT "+table.columns+" FROM "+table.name+" LIMIT 0")
		if err != nil {
			return fmt.Errorf("check %s schema: %w", table.name, err)
		}
		if err := rows.Close(); err != nil {
			return err
		}
	}
	return nil
}
