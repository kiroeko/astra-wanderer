// Package postgres provides a database pool and transaction primitives.
package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/stdlib"
)

type PoolConfig struct {
	MaxOpenConnections int
	MaxIdleConnections int
	MaxIdleTime        time.Duration
	MaxLifetime        time.Duration
}

func DefaultPool() PoolConfig {
	return PoolConfig{MaxOpenConnections: 24, MaxIdleConnections: 8,
		MaxIdleTime: 5 * time.Minute, MaxLifetime: 30 * time.Minute}
}

func (p PoolConfig) Validate() error {
	if p.MaxOpenConnections < 1 {
		return errors.New("max_open_connections must be positive")
	}
	if p.MaxIdleConnections < 0 || p.MaxIdleConnections > p.MaxOpenConnections {
		return errors.New("max_idle_connections must be between 0 and max_open_connections")
	}
	if p.MaxIdleTime < 0 || p.MaxLifetime < 0 {
		return errors.New("max_idle_time and max_lifetime must be non-negative durations")
	}
	return nil
}

// Open checks connectivity and opens a pool without installing any schema.
// The connection configuration also permits dedicated LISTEN connections.
func Open(ctx context.Context, dsn string, pool PoolConfig) (*sql.DB, *pgx.ConnConfig, error) {
	if err := pool.Validate(); err != nil {
		return nil, nil, err
	}
	if strings.TrimSpace(dsn) == "" {
		return nil, nil, errors.New("a PostgreSQL connection string is required")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil || config.Database == "" {
		// The driver's parse error may contain the raw connection string.
		return nil, nil, errors.New("provide a valid PostgreSQL connection string with a database name")
	}
	config.RuntimeParams["timezone"] = "UTC"
	config.RuntimeParams["search_path"] = "public"
	if config.ConnectTimeout <= 0 {
		config.ConnectTimeout = 3 * time.Second
	}
	probe, cancel := context.WithTimeout(ctx, config.ConnectTimeout)
	defer cancel()
	db := stdlib.OpenDB(*config, stdlib.OptionAfterConnect(func(_ context.Context, conn *pgx.Conn) error {
		conn.TypeMap().RegisterType(&pgtype.Type{Name: "timestamptz", OID: pgtype.TimestamptzOID,
			Codec: &pgtype.TimestamptzCodec{ScanLocation: time.UTC}})
		return nil
	}))
	db.SetMaxOpenConns(pool.MaxOpenConnections)
	db.SetMaxIdleConns(pool.MaxIdleConnections)
	db.SetConnMaxIdleTime(pool.MaxIdleTime)
	db.SetConnMaxLifetime(pool.MaxLifetime)
	if err := db.PingContext(probe); err != nil {
		db.Close()
		return nil, nil, fmt.Errorf("connect to PostgreSQL: %w", err)
	}
	return db, config, nil
}

// InTx invokes the operation once, preserving the error for callers that
// already have an idempotent retry policy.
func InTx[T any](ctx context.Context, db *sql.DB, operation func(*sql.Tx) (T, error)) (T, error) {
	var zero T
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	value, err := operation(tx)
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	return value, nil
}
