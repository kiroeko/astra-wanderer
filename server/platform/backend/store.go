package backend

import (
	"context"
	"database/sql"

	"github.com/jackc/pgx/v5"
	"github.com/kiroeko/astra-wanderer/server/platform/application/commerce"
	configapp "github.com/kiroeko/astra-wanderer/server/platform/application/configs"
	economyapp "github.com/kiroeko/astra-wanderer/server/platform/application/economy"
	relationshipapp "github.com/kiroeko/astra-wanderer/server/platform/application/relationships"
	tournamentapp "github.com/kiroeko/astra-wanderer/server/platform/application/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/application/trading"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/chat"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/configs"
	"github.com/kiroeko/astra-wanderer/server/platform/services/storage"
)

var (
	ErrInvalid      = postgres.ErrInvalid
	ErrUnauthorized = identity.ErrUnauthorized
	ErrForbidden    = identity.ErrForbidden
	ErrNotFound     = postgres.ErrNotFound
	ErrConflict     = postgres.ErrConflict
)

type Store struct {
	storage.Repository
	*relationshipapp.Social
	*economyapp.Queries
	*trading.Market
	assetAdmin           *economyapp.Administration
	purchases            *commerce.Purchases
	subscriptions        *commerce.Subscriptions
	reports              *commerce.Reports
	Inbox                inbox.Repository
	Chat                 *chat.Repository
	Configs              *configs.Repository
	configPublication    configapp.Publication
	Guilds               guilds.Repository
	Scoreboards          scoreboards.Repository
	Tournaments          tournaments.Repository
	tournamentPlayers    *tournamentapp.Players
	tournamentAdmin      *tournamentapp.Administration
	tournamentSettlement *tournamentapp.Settlement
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
	social, err := relationshipapp.New(db, relationshipapp.Effects{
		Notify: inbox.NotifyTx,
		Removed: func(ctx context.Context, tx *sql.Tx, first, second string, removed bool) error {
			return publishFriendRemoval(ctx, tx, relationship{first, second}, removed)
		},
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	chatStore, err := chat.New(db, chat.Effects{NotifyDirect: inbox.NotifyTx, JoinedDelivery: true})
	if err != nil {
		db.Close()
		return nil, err
	}
	economy, err := economyapp.NewQueries(db)
	if err != nil {
		db.Close()
		return nil, err
	}
	assetAdmin, err := economyapp.NewAdministration(db, GoldCurrency, notifyAssetGrant)
	if err != nil {
		db.Close()
		return nil, err
	}
	market, err := trading.New(db, GoldCurrency, trading.Effects{
		AuthorizeOffer: func(ctx context.Context, tx *sql.Tx, seller, buyer string) error {
			return ensureUnblocked(ctx, tx, orderedPair(seller, buyer))
		},
		NotifyOffer: inbox.NotifyTx,
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	purchases, err := commerce.NewPurchases(db, GoldCurrency)
	if err != nil {
		db.Close()
		return nil, err
	}
	subscriptions, err := commerce.NewSubscriptions(db)
	if err != nil {
		db.Close()
		return nil, err
	}
	reports, err := commerce.NewReports(db, purchases)
	if err != nil {
		db.Close()
		return nil, err
	}
	tournamentPlayers, err := tournamentapp.NewPlayers(db, func(ctx context.Context, account, character string) error {
		return economyapp.RequireCharacterOwner(ctx, db, account, character)
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	tournamentAdmin, err := tournamentapp.NewAdministration(db)
	if err != nil {
		db.Close()
		return nil, err
	}
	tournamentSettlement, err := tournamentapp.NewSettlement(db, pendingTournamentWins, stageTournamentPayout)
	if err != nil {
		db.Close()
		return nil, err
	}
	publisherContext, stopPublishers := context.WithCancel(context.Background())
	return &Store{db: db, Repository: storage.New(db), Social: social, Queries: economy, Market: market, Inbox: inbox.New(db), Chat: chatStore,
		Configs: configsStore, configPublication: publication, assetAdmin: assetAdmin, purchases: purchases, subscriptions: subscriptions, reports: reports,
		Guilds: guilds.New(db, guilds.Effects{
			AuthorizeInvite: func(ctx context.Context, tx *sql.Tx, from, to string) error {
				return ensureUnblocked(ctx, tx, orderedPair(from, to))
			},
			Notify: inbox.NotifyTx, InvalidateMembership: invalidateGuildChat,
		}),
		Scoreboards: scoreboards.New(db), Tournaments: tournaments.New(db), pool: pool, passwords: credentials.NewPasswords(),
		tournamentPlayers: tournamentPlayers, tournamentAdmin: tournamentAdmin, tournamentSettlement: tournamentSettlement,
		livePublisherConfig: config.Copy(), livePublisherContext: publisherContext, stopLivePublishers: stopPublishers,
	}, nil
}

func (s *Store) Close() error {
	s.stopLivePublishers()
	return s.db.Close()
}

func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

func DuplicateRecord(err error) error {
	return postgres.DuplicateRecord(err)
}

// SQLState retrieves a PostgreSQL SQLSTATE through wrapped database errors.
func SQLState(err error) string {
	return postgres.SQLState(err)
}

func IsMissing(err error) bool { return postgres.IsMissing(err) }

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
