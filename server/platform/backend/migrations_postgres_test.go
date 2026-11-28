package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestPostgresConcurrentMigrationSessions(t *testing.T) {
	dsn := os.Getenv("ASTRA_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set ASTRA_TEST_POSTGRES_DSN to use a disposable PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	open := func() *Store {
		store, err := OpenPostgreSQL(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		return store
	}
	first, second := open(), open()

	suffix := strings.ToLower(rand.Text())
	marker := "astra_migration_probe_" + suffix
	versions := "astra_migration_version_" + suffix
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), 3*time.Second)
		defer done()
		if _, err := first.db.ExecContext(cleanup, "DROP TABLE IF EXISTS "+marker+", "+versions); err != nil {
			t.Errorf("clean migration probe: %v", err)
		}
	})
	files := fstest.MapFS{"00001_probe.sql": {Data: []byte(`-- +goose Up
CREATE TABLE ` + marker + ` (id integer PRIMARY KEY);
SELECT pg_sleep(0.1);
INSERT INTO ` + marker + ` (id) VALUES (1);
`)}}
	start, results := make(chan struct{}), make(chan error, 2)
	for _, store := range []*Store{first, second} {
		go func() {
			<-start
			results <- store.ApplyMigrations(ctx, files, versions)
		}()
	}
	close(start)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}

	var applied, records int
	if err := second.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+versions+" WHERE version_id = $1 AND is_applied", schemaVersion).
		Scan(&applied); err != nil || applied != 1 {
		t.Fatalf("migration was not applied exactly once: %d, %v", applied, err)
	}
	if err := second.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+marker).Scan(&records); err != nil || records != 1 {
		t.Fatalf("migration's transaction did not commit exactly once: %d, %v", records, err)
	}
	var timezone, schema string
	if err := first.db.QueryRowContext(ctx, `SELECT current_setting('TimeZone'), current_schema()`).Scan(&timezone, &schema); err != nil ||
		timezone != "UTC" || schema != "public" {
		t.Fatalf("unexpected session settings: %s, %s, %v", timezone, schema, err)
	}
	_, err := InTx(ctx, first, func(tx *sql.Tx) (struct{}, error) {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+marker+" (id) VALUES ($1)", 1)
		return struct{}{}, fmt.Errorf("probe uniqueness: %w", err)
	})
	if SQLState(err) != "23505" || !errors.Is(DuplicateRecord(err), ErrConflict) {
		t.Fatalf("unexpected duplicate SQLSTATE: %q, %v", SQLState(err), err)
	}
}
