package backend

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
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/configs"
)

var (
	ErrInvalid      = errors.New("invalid request")
	ErrUnauthorized = identity.ErrUnauthorized
	ErrForbidden    = identity.ErrForbidden
	ErrNotFound     = errors.New("record not found")
	ErrConflict     = errors.New("record already exists or has changed")
)

type Store struct {
	Inbox                inbox.Repository
	Configs              *configs.Repository
	Guilds               guilds.Repository
	Scoreboards          scoreboards.Repository
	Tournaments          tournaments.Repository
	db                   *sql.DB
	pool                 DatabasePoolConfig
	passwords            *credentials.Passwords
	livePublisherConfig  *pgx.ConnConfig
	livePublisherContext context.Context
	stopLivePublishers   context.CancelFunc
}

func OpenStore(ctx context.Context, dsn string) (*Store, error) {
	return OpenPostgreSQL(ctx, dsn)
}

// DatabasePoolConfig sets the per-process SQL connection budget.
type DatabasePoolConfig struct {
	MaxOpenConnections int
	MaxIdleConnections int
	MaxIdleTime        time.Duration
	MaxLifetime        time.Duration
}

func DefaultDatabasePoolConfig() DatabasePoolConfig {
	return DatabasePoolConfig{MaxOpenConnections: 24, MaxIdleConnections: 8,
		MaxIdleTime: 5 * time.Minute, MaxLifetime: 30 * time.Minute}
}

func (p DatabasePoolConfig) Validate() error {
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

// OpenPostgreSQL opens the application's dedicated database. The operator
// applies the schema separately from starting the game process.
func OpenPostgreSQL(ctx context.Context, dsn string) (*Store, error) {
	return OpenPostgreSQLWithPool(ctx, dsn, DefaultDatabasePoolConfig())
}

// OpenPostgreSQLWithPool opens a store with an explicit connection budget.
func OpenPostgreSQLWithPool(ctx context.Context, dsn string, pool DatabasePoolConfig) (*Store, error) {
	if err := pool.Validate(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(dsn) == "" {
		return nil, errors.New("a PostgreSQL connection string is required")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil || config.Database == "" {
		// The driver's parse error may contain the raw connection string.
		return nil, errors.New("provide a valid PostgreSQL connection string with a database name")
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
		return nil, fmt.Errorf("connect to PostgreSQL: %w", err)
	}
	publisherContext, stopPublishers := context.WithCancel(context.Background())
	return &Store{db: db, Inbox: inbox.New(db),
		Configs: configs.New(db, func(ctx context.Context, tx *sql.Tx, key string) error {
			return markLive(ctx, tx, configTopic(key))
		}),
		Guilds:      guilds.New(db, guilds.Effects{Notify: inbox.NotifyTx, InvalidateMembership: invalidateGuildChat}),
		Scoreboards: scoreboards.New(db), Tournaments: tournaments.New(db), pool: pool, passwords: credentials.NewPasswords(),
		livePublisherConfig: config.Copy(), livePublisherContext: publisherContext, stopLivePublishers: stopPublishers,
	}, nil
}

func (s *Store) Close() error {
	s.stopLivePublishers()
	return s.db.Close()
}

func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

func DuplicateRecord(err error) error {
	if SQLState(err) == "23505" {
		return ErrConflict
	}
	return err
}

// SQLState retrieves a PostgreSQL SQLSTATE through wrapped database errors.
func SQLState(err error) string {
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		return state.SQLState()
	}
	return ""
}

func IsMissing(err error) bool { return errors.Is(err, sql.ErrNoRows) }

func lockAccounts(ctx context.Context, tx *sql.Tx, orderedIDs ...string) error {
	err := identity.LockAccounts(ctx, tx, orderedIDs...)
	if IsMissing(err) {
		return ErrNotFound
	}
	return err
}

// InTx invokes the operation once. Callers can retry their own idempotent
// operations using the returned SQLSTATE or ambiguous connection error.
func InTx[T any](ctx context.Context, store interface{ DB() *sql.DB }, operation func(*sql.Tx) (T, error)) (T, error) {
	var zero T
	tx, err := store.DB().BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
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
