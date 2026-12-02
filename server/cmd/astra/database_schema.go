//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/schema"
)

func prepareDatabaseSchema(ctx context.Context, store *backend.Store) error {
	if err := installEmptyDatabase(ctx, store.DB()); err != nil {
		return fmt.Errorf("initialize current database schema: %w", err)
	}
	if err := errors.Join(store.CheckSchema(ctx), game.CheckSchema(ctx, store)); err != nil {
		return fmt.Errorf("database schema does not match the current v1; select an empty Astra database: %w", err)
	}
	return nil
}

func installEmptyDatabase(ctx context.Context, db *sql.DB) error {
	// The emptiness query must see commits by a host that acquired the lock
	// first, even if the database's default isolation keeps an older snapshot.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1)", schema.AdvisoryLockKey); err != nil {
		return err
	}
	var populated bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
		WHERE n.nspname=current_schema() AND c.relkind IN ('r','p','v','m','f','S'))`).Scan(&populated); err != nil {
		return err
	}
	if !populated {
		if err := backend.InstallSchemaTx(ctx, tx); err != nil {
			return fmt.Errorf("create platform schema: %w", err)
		}
		if err := game.InstallSchemaTx(ctx, tx); err != nil {
			return fmt.Errorf("create game schema: %w", err)
		}
	}
	return tx.Commit()
}
