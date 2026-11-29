// Package schema installs the PostgreSQL v1 components selected by an application.
package schema

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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
	for _, component := range components {
		if err := installComponent(ctx, tx, component); err != nil {
			return err
		}
	}
	return nil
}

type reader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func installed(ctx context.Context, db reader, name string) (bool, error) {
	var version int
	err := db.QueryRowContext(ctx, `SELECT version FROM platform_schema_components WHERE component = $1`, name).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s schema version: %w", name, err)
	}
	if version != Version {
		return false, fmt.Errorf("component %s has schema version %d, requires %d", name, version, Version)
	}
	return true, nil
}

func installComponent(ctx context.Context, tx *sql.Tx, component Component) error {
	if err := require(ctx, tx, component.Requires); err != nil {
		return fmt.Errorf("dependencies of %s: %w", component.Name, err)
	}
	found, err := installed(ctx, tx, component.Name)
	if err != nil || found {
		return err
	}
	if _, err := tx.ExecContext(ctx, component.DDL); err != nil {
		return fmt.Errorf("install %s schema: %w", component.Name, err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO platform_schema_components (component, version) VALUES ($1, $2)`, component.Name, Version)
	return err
}

// Check verifies the declared component selection using a read-only connection.
func Check(ctx context.Context, db *sql.DB, components ...Component) error {
	for _, component := range components {
		if err := require(ctx, db, component.Requires); err != nil {
			return err
		}
		if err := require(ctx, db, []string{component.Name}); err != nil {
			return err
		}
	}
	return nil
}

// CheckSelection also rejects components outside the application's declared
// selection. A program that runs data cleanup uses this check before starting
// so its cleanup covers the same database components as its installation.
func CheckSelection(ctx context.Context, db *sql.DB, components ...Component) error {
	if err := Check(ctx, db, components...); err != nil {
		return err
	}
	names := make([]string, 0, len(components))
	for _, component := range components {
		names = append(names, component.Name)
	}
	var unexpected string
	err := db.QueryRowContext(ctx, `SELECT component FROM platform_schema_components
		WHERE NOT (component = ANY($1)) ORDER BY component LIMIT 1`, names).Scan(&unexpected)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("installed schema component %s is outside the application selection", unexpected)
}

func require(ctx context.Context, db reader, names []string) error {
	for _, name := range names {
		found, err := installed(ctx, db, name)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("install required schema component %s", name)
		}
	}
	return nil
}
