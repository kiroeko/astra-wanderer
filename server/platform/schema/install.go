// Package schema installs the PostgreSQL v1 components selected by an application.
package schema

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"

	"github.com/pressly/goose/v3/database"
)

const Version = 1

// AdvisoryLockKey is shared with the full platform and game migrations.
const AdvisoryLockKey int64 = 0x4173747261536368

type Component struct {
	Name     string
	Requires []string
	DDL      string
}

func Install(ctx context.Context, db *sql.DB, components ...Component) error {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := InstallTx(ctx, tx, components...); err != nil {
		return err
	}
	return tx.Commit()
}

// InstallTx records each selected component alongside its DDL in the caller's
// transaction. The caller supplies the complete selection in dependency order.
func InstallTx(ctx context.Context, tx *sql.Tx, components ...Component) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, AdvisoryLockKey); err != nil {
		return fmt.Errorf("lock platform schema: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS platform_schema_components (
		component TEXT PRIMARY KEY, version INTEGER NOT NULL CHECK (version > 0))`); err != nil {
		return fmt.Errorf("create platform schema registry: %w", err)
	}
	versions, err := readVersions(ctx, tx)
	if err != nil {
		return err
	}
	var pending []Component
	selected := make(map[string]bool, len(components))
	for _, component := range components {
		if selected[component.Name] {
			return fmt.Errorf("schema component %s is selected twice", component.Name)
		}
		selected[component.Name] = true
		if err := checkDependencies(versions, component); err != nil {
			return err
		}
		if version, found := versions[component.Name]; found {
			if err := checkVersion(component.Name, version); err != nil {
				return err
			}
			continue
		}
		versions[component.Name] = Version
		pending = append(pending, component)
	}
	for _, component := range pending {
		if _, err := tx.ExecContext(ctx, component.DDL); err != nil {
			return fmt.Errorf("install %s schema: %w", component.Name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO platform_schema_components (component, version)
			VALUES ($1, $2)`, component.Name, Version); err != nil {
			return fmt.Errorf("record %s schema: %w", component.Name, err)
		}
	}
	return nil
}

// RecordV1Tx writes the version metadata read by the schema checks. The
// caller commits this together with the current v1 table definitions.
func RecordV1Tx(ctx context.Context, tx *sql.Tx, name string) error {
	versions, err := database.NewStore(database.DialectPostgres, name)
	if err != nil {
		return err
	}
	if err := versions.CreateVersionTable(ctx, tx); err != nil {
		return err
	}
	if err := versions.Insert(ctx, tx, database.InsertRequest{Version: 0}); err != nil {
		return err
	}
	return versions.Insert(ctx, tx, database.InsertRequest{Version: Version})
}

func readVersions(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) (map[string]int, error) {
	rows, err := db.QueryContext(ctx, `SELECT component, version FROM platform_schema_components`)
	if err != nil {
		return nil, fmt.Errorf("read installed schema components: %w", err)
	}
	defer rows.Close()
	versions := make(map[string]int)
	for rows.Next() {
		var name string
		var version int
		if err := rows.Scan(&name, &version); err != nil {
			return nil, err
		}
		versions[name] = version
	}
	return versions, rows.Err()
}

// Check verifies the declared component selection using a read-only connection.
func Check(ctx context.Context, db *sql.DB, components ...Component) error {
	versions, err := readVersions(ctx, db)
	if err != nil {
		return err
	}
	return checkComponents(versions, components)
}

func checkComponents(versions map[string]int, components []Component) error {
	for _, component := range components {
		if err := checkDependencies(versions, component); err != nil {
			return err
		}
		if err := require(versions, component.Name); err != nil {
			return err
		}
	}
	return nil
}

// CheckSelection also rejects components outside the application's declared
// selection. A program that runs data cleanup uses this check before starting
// so its cleanup covers the same database components as its installation.
func CheckSelection(ctx context.Context, db *sql.DB, components ...Component) error {
	versions, err := readVersions(ctx, db)
	if err != nil {
		return err
	}
	if err := checkComponents(versions, components); err != nil {
		return err
	}
	for _, component := range components {
		delete(versions, component.Name)
	}
	if len(versions) != 0 {
		return fmt.Errorf("installed schema components outside application selection: %v", slices.Sorted(maps.Keys(versions)))
	}
	return nil
}

func checkDependencies(versions map[string]int, component Component) error {
	for _, name := range component.Requires {
		if err := require(versions, name); err != nil {
			return fmt.Errorf("dependencies of %s: %w", component.Name, err)
		}
	}
	return nil
}

func require(versions map[string]int, name string) error {
	version, found := versions[name]
	if !found {
		return fmt.Errorf("install required schema component %s", name)
	}
	return checkVersion(name, version)
}

func checkVersion(name string, version int) error {
	if version != Version {
		return fmt.Errorf("component %s has schema version %d, requires %d", name, version, Version)
	}
	return nil
}
