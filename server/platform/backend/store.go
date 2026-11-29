package backend

import (
	"context"
	"database/sql"
	"errors"

	"github.com/jackc/pgx/v5"
	configapp "github.com/kiroeko/astra-wanderer/server/platform/application/configs"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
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
	configPublication    configapp.Publication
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
type DatabasePoolConfig = postgres.PoolConfig

func DefaultDatabasePoolConfig() DatabasePoolConfig {
	return postgres.DefaultPool()
}

// OpenPostgreSQL opens the application's dedicated database. The operator
// applies the schema separately from starting the game process.
func OpenPostgreSQL(ctx context.Context, dsn string) (*Store, error) {
	return OpenPostgreSQLWithPool(ctx, dsn, DefaultDatabasePoolConfig())
}

// OpenPostgreSQLWithPool opens a store with an explicit connection budget.
func OpenPostgreSQLWithPool(ctx context.Context, dsn string, pool DatabasePoolConfig) (*Store, error) {
	db, config, err := postgres.Open(ctx, dsn, pool)
	if err != nil {
		return nil, err
	}
	configsStore := configs.New(db, func(ctx context.Context, tx *sql.Tx, key string) error {
		return markLive(ctx, tx, configTopic(key))
	})
	publication, err := configapp.NewPublication(db, configsStore)
	if err != nil {
		db.Close()
		return nil, err
	}
	publisherContext, stopPublishers := context.WithCancel(context.Background())
	return &Store{db: db, Inbox: inbox.New(db),
		Configs: configsStore, configPublication: publication,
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
	return postgres.InTx(ctx, store.DB(), operation)
}

// DB gives application repositories access to the configured connection pool.
func (s *Store) DB() *sql.DB { return s.db }
