package backend

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/pressly/goose/v3"
)

const schemaVersion int64 = 1

//go:embed migrations/*.sql
var migrations embed.FS

func (s *Store) Migrate(ctx context.Context) (result error) {
	// Goose checks pending versions before taking its provider lock. MySQL DDL
	// commits immediately, so guard both that check and the migration itself.
	lock, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := lockSchema(ctx, lock); err != nil {
		return err
	}
	defer func() { result = errors.Join(result, unlockSchema(ctx, lock)) }()

	files, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return err
	}
	provider, err := goose.NewProvider(goose.DialectMySQL, s.db, files)
	if err != nil {
		return err
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("apply MySQL migrations: %w", err)
	}
	err = s.CheckSchema(ctx)
	if !errors.Is(err, errMissingV1IndexTables) {
		return err
	}
	// During development v1 can acquire tables without changing the version.
	// Its Up statements are all CREATE TABLE IF NOT EXISTS. Replay only v1,
	// under the same schema lock, without changing the existing Goose ledger.
	bootstrap, err := goose.NewProvider(goose.DialectMySQL, s.db, files, goose.WithDisableVersioning(true))
	if err != nil {
		return err
	}
	if _, err := bootstrap.ApplyVersion(ctx, 1, true); err != nil {
		return fmt.Errorf("create missing v1 tables: %w", err)
	}
	return s.CheckSchema(ctx)
}

var errMissingV1IndexTables = errors.New("v1 storage index tables are missing, run the migrate command")

// CheckSchema is read-only so the running game can use a MySQL account with no
// DDL permissions. Run migrations with a separate provisioning credential.
func (s *Store) CheckSchema(ctx context.Context) error {
	var applied sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(version_id) FROM goose_db_version WHERE is_applied = TRUE`).Scan(&applied)
	if err != nil {
		return fmt.Errorf("check installed schema, run the migrate command first: %w", err)
	}
	if !applied.Valid || applied.Int64 != schemaVersion {
		return fmt.Errorf("database schema is %d, server requires %d", applied.Int64, schemaVersion)
	}
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE()
		AND table_name IN ('storage_index_scopes', 'storage_index_definitions', 'storage_index_values')`).Scan(&count); err != nil {
		return err
	}
	if count != 3 {
		return errMissingV1IndexTables
	}
	// Earlier pre-release v1 databases can share the same migration number
	// while lacking the map identity needed to recover a closed room's drops.
	rows, err := s.db.QueryContext(ctx, "SELECT map_key FROM exploration_drops LIMIT 0")
	if err != nil {
		var dbErr *mysql.MySQLError
		if errors.As(err, &dbErr) && dbErr.Number == 1054 {
			return fmt.Errorf("development v1 schema lacks exploration_drops.map_key; back up data and initialize a fresh database with the current v1 schema: %w", err)
		}
		return fmt.Errorf("check exploration_drops schema: %w", err)
	}
	return rows.Close()
}

const schemaLockName = `CONCAT('astra-schema-', LEFT(SHA2(DATABASE(), 256), 40))`

func lockSchema(ctx context.Context, conn *sql.Conn) error {
	var locked sql.NullInt64
	if err := conn.QueryRowContext(ctx, `SELECT GET_LOCK(`+schemaLockName+`, 3)`).Scan(&locked); err != nil {
		return err
	}
	if !locked.Valid || locked.Int64 != 1 {
		return errors.New("another process owns the MySQL migration lock")
	}
	return nil
}

func unlockSchema(ctx context.Context, conn *sql.Conn) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	var released sql.NullInt64
	err := conn.QueryRowContext(ctx, `SELECT RELEASE_LOCK(`+schemaLockName+`)`).Scan(&released)
	if err == nil && released.Valid && released.Int64 == 1 {
		return nil
	}
	// Discard the connection so an uncertain lock cannot return to the pool.
	conn.Raw(func(any) error { return driver.ErrBadConn })
	return errors.Join(err, errors.New("release MySQL migration lock"))
}
