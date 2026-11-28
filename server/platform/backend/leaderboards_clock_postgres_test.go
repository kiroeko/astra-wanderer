package backend

import (
	"context"
	"testing"
	"time"
)

// Only fixture sessions put the test schema ahead of pg_catalog. Production
// and other test connections keep using PostgreSQL's own time functions.
func testPostgresRankClock(t *testing.T, ctx context.Context, hosts ...*Store) func(time.Time) {
	t.Helper()
	for _, host := range hosts {
		host.db.SetMaxOpenConns(1)
		host.db.SetMaxIdleConns(1)
	}
	for _, query := range []string{
		`CREATE SCHEMA IF NOT EXISTS astra_rank_clock`,
		`CREATE OR REPLACE FUNCTION astra_rank_clock.statement_timestamp()
		RETURNS timestamptz LANGUAGE SQL STABLE AS $$
			SELECT COALESCE(NULLIF(pg_catalog.current_setting('astra.test_rank_time', TRUE), '')::timestamptz,
			                pg_catalog.statement_timestamp())
		$$`,
	} {
		if _, err := hosts[0].db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	return func(now time.Time) {
		t.Helper()
		for _, host := range hosts {
			setPostgresRankTestTime(t, ctx, host, now)
		}
	}
}

func setPostgresRankTestTime(t *testing.T, ctx context.Context, host *Store, now time.Time) {
	t.Helper()
	now = now.UTC().Truncate(time.Microsecond)
	if _, err := host.db.ExecContext(ctx, `SELECT pg_catalog.set_config('search_path', 'astra_rank_clock, pg_catalog, public', FALSE),
		pg_catalog.set_config('astra.test_rank_time', $1, FALSE)`, now.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	var actual time.Time
	if err := host.db.QueryRowContext(ctx, `SELECT statement_timestamp()`).Scan(&actual); err != nil || !actual.Equal(now) {
		t.Fatalf("fixture time is %s, want %s: %v", actual, now, err)
	}
}

func stagePostgresRankTestReward(t *testing.T, ctx context.Context, host *Store, result RoomReward) {
	t.Helper()
	if err := host.stageRoomReward(ctx, result); err != nil {
		t.Fatal(err)
	}
	// The production table default resolves to pg_catalog at migration time.
	if _, err := host.db.ExecContext(ctx, `UPDATE reward_outbox SET retry_at = statement_timestamp() WHERE result_id = $1`, result.ID); err != nil {
		t.Fatal(err)
	}
}
