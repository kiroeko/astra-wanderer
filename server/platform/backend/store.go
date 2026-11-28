package backend

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
)

var (
	ErrInvalid      = errors.New("invalid request")
	ErrUnauthorized = errors.New("invalid credentials or expired session")
	ErrForbidden    = errors.New("permission denied")
	ErrNotFound     = errors.New("record not found")
	ErrConflict     = errors.New("record already exists or has changed")
)

type Store struct {
	db            *sql.DB
	passwordSlots chan struct{}
	configSchemas sync.Map // string config key -> *configContract
}

// OpenStore connects to an existing, dedicated MySQL database. The operator
// applies the schema separately from starting the game process.
func OpenStore(ctx context.Context, dsn string) (*Store, error) {
	config, err := mysql.ParseDSN(dsn)
	if err != nil || config.DBName == "" {
		return nil, errors.New("provide a MySQL DSN with a database name")
	}
	return OpenMySQL(ctx, config)
}

// OpenMySQL configures the game database's connection pool and session options.
func OpenMySQL(ctx context.Context, source *mysql.Config) (*Store, error) {
	if source == nil || source.DBName == "" {
		return nil, errors.New("a MySQL database name is required")
	}
	config := source.Clone()
	config.Loc = time.UTC
	config.ParseTime = true
	config.MultiStatements = false
	if config.Params == nil {
		config.Params = make(map[string]string)
	}
	// Single-statement writes must be durable when ExecContext returns, even
	// if the MySQL server's global autocommit default was changed.
	config.Params["autocommit"] = "1"
	config.Params["time_zone"] = "'+00:00'"
	if config.Timeout <= 0 {
		config.Timeout = 3 * time.Second
	}
	if config.ReadTimeout <= 0 {
		config.ReadTimeout = 5 * time.Second
	}
	if config.WriteTimeout <= 0 {
		config.WriteTimeout = 5 * time.Second
	}
	connector, err := mysql.NewConnector(config)
	if err != nil {
		return nil, errors.New("invalid MySQL connection parameters")
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(24)
	db.SetMaxIdleConns(8)
	db.SetConnMaxIdleTime(5 * time.Minute)
	db.SetConnMaxLifetime(30 * time.Minute)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("connect to MySQL: %w", err)
	}
	return &Store{db: db, passwordSlots: make(chan struct{}, min(4, runtime.GOMAXPROCS(0)))}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

func DuplicateRecord(err error) error {
	var mysqlError *mysql.MySQLError
	if errors.As(err, &mysqlError) && mysqlError.Number == 1062 {
		return ErrConflict
	}
	return err
}

func IsMissing(err error) bool { return errors.Is(err, sql.ErrNoRows) }

func InTx[T any](ctx context.Context, store *Store, operation func(*sql.Tx) (T, error)) (T, error) {
	var zero T
	tx, err := store.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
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

// DB gives application repositories access to the configured connection pool.
func (s *Store) DB() *sql.DB { return s.db }
