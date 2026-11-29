package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

type roomPublishFault struct {
	commit      atomic.Bool
	loseLookup  bool
	lookupDown  atomic.Bool
	afterCommit func()
}

type roomPublishTestConnector struct {
	driver.Connector
	fault *roomPublishFault
}

func (c roomPublishTestConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &roomPublishTestConn{Conn: conn.(*stdlib.Conn), fault: c.fault}, nil
}

type roomPublishTestConn struct {
	*stdlib.Conn
	fault *roomPublishFault
}

func (c *roomPublishTestConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if c.fault.lookupDown.Load() {
		return nil, io.ErrUnexpectedEOF
	}
	tx, err := c.Conn.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return roomPublishTestTx{Tx: tx, fault: c.fault}, nil
}

type roomPublishTestTx struct {
	driver.Tx
	fault *roomPublishFault
}

func (tx roomPublishTestTx) Commit() error {
	if err := tx.Tx.Commit(); err != nil {
		return err
	}
	if tx.fault.commit.Swap(false) {
		if tx.fault.afterCommit != nil {
			tx.fault.afterCommit()
		}
		tx.fault.lookupDown.Store(tx.fault.loseLookup)
		return io.ErrUnexpectedEOF
	}
	return nil
}

func TestPostgresRoomCreationResolvesLostCommitReply(t *testing.T) {
	for _, tc := range []struct {
		name          string
		loseLookup    bool
		drainOnCommit bool
	}{
		{name: "confirm published room"},
		{name: "reap unresolved publication", loseLookup: true},
		{name: "drain while confirming publication", drainOnCommit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observer, workerStore := testPostgresStore(t), testPostgresStore(t)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			config, err := pgx.ParseConfig(os.Getenv("ASTRA_TEST_POSTGRES_DSN"))
			if err != nil {
				t.Fatal(err)
			}
			fault := &roomPublishFault{loseLookup: tc.loseLookup}
			if err := workerStore.db.Close(); err != nil {
				t.Fatal(err)
			}
			workerStore.db = sql.OpenDB(roomPublishTestConnector{Connector: stdlib.GetConnector(*config), fault: fault})
			_, worker, _, _ := roomTestHostsOnStores(t, ctx, observer, workerStore)
			owner := roomTestSession(t, ctx, observer, Player, "game")
			request := roomdirectory.CreateRoom{Name: "Uncertain publication", Mode: "listing"}
			requestID := rand.Text()
			if tc.drainOnCommit {
				fault.afterCommit = func() {
					if err := worker.Drain(ctx); err != nil {
						t.Error(err)
					}
				}
			}
			fault.commit.Store(true)
			created, createErr := worker.create(ctx, owner.ID, request, requestID, false)
			fault.lookupDown.Store(false)
			stored, err := roomdirectory.New(observer.db).ByRequest(ctx, owner.ID, requestID, request)
			if tc.drainOnCommit {
				if !errors.Is(createErr, netcode.ErrRoomLocked) || !errors.Is(err, roomdirectory.ErrNotFound) {
					t.Fatalf("drain exposed the already committed room: %+v, %v, %v", stored, createErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("PostgreSQL did not commit the injected operation: %v", err)
			}
			if tc.loseLookup {
				if !errors.Is(createErr, io.ErrUnexpectedEOF) || worker.LocalRoomActive(stored.ID) {
					t.Fatalf("unresolved publication returned a live room: %+v, %v", created, createErr)
				}
				if _, err := worker.create(ctx, owner.ID, request, requestID, false); !errors.Is(err, roomdirectory.ErrUnavailable) {
					t.Fatalf("same-host retry reused a closed room: %v", err)
				}
				if err := worker.Reap(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := roomdirectory.New(observer.db).Get(ctx, stored.ID); !errors.Is(err, roomdirectory.ErrNotFound) {
					t.Fatalf("unresolved publication remained after reaping: %v", err)
				}
				if retry, err := worker.create(ctx, owner.ID, request, requestID, false); err != nil || retry.ID == stored.ID {
					t.Fatalf("create could not be retried after cleanup: %+v, %v", retry, err)
				}
				return
			}
			if createErr != nil || stored.ID != created.ID || !worker.LocalRoomActive(stored.ID) {
				t.Fatalf("lost reply discarded the committed runtime: %+v, %+v, %v", stored, created, createErr)
			}
			retry, err := worker.create(ctx, owner.ID, request, requestID, false)
			if err != nil || retry.ID != stored.ID {
				t.Fatalf("retry created another room: %+v, %v", retry, err)
			}
		})
	}
}

func TestPostgresRoomCreationRollsBackFailedWorldPreparation(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	mode := Mode{Key: "saved-" + strings.ToLower(rand.Text()), Persistent: true, Options: netcode.RoomOptions{
		Config: netcode.DefaultRoomConfig(), Initial: []byte(`{}`), NewWorld: func([]byte) (netcode.World, error) { return idleWorld{}, nil },
	}}
	_, worker, _, _ := roomTestHostsWithWorker(t, ctx, store, mode)
	owner := roomTestSession(t, ctx, store, Player, "game")
	suffix := strings.ToLower(rand.Text())
	function, trigger := "test_world_format_"+suffix, "test_world_insert_"+suffix
	// Corrupt the world only inside the room transaction, after the insert.
	// Preparation must reject the world and roll back the entire publication.
	if _, err := store.db.ExecContext(ctx, fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.mode_key = '%s' THEN UPDATE world_states SET format_version = 2 WHERE id = NEW.world_id;
		END IF; RETURN NEW; END $$;
		CREATE TRIGGER %s AFTER INSERT ON hosted_rooms FOR EACH ROW EXECUTE FUNCTION %s()`, function, mode.Key, trigger, function)); err != nil {
		t.Fatal(err)
	}
	removeTrigger := func() error {
		_, err := store.db.ExecContext(context.Background(), fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON hosted_rooms;
			DROP FUNCTION IF EXISTS %s()`, trigger, function))
		return err
	}
	t.Cleanup(func() { _ = removeTrigger() })
	request := roomdirectory.CreateRoom{Name: "Prepared world", Mode: mode.Key}
	requestID := rand.Text()
	if _, err := worker.create(ctx, owner.ID, request, requestID, false); !errors.Is(err, worlds.ErrCorrupt) {
		t.Fatalf("invalid world was published: %v", err)
	}
	if _, err := roomdirectory.New(store.db).ByRequest(ctx, owner.ID, requestID, request); !errors.Is(err, roomdirectory.ErrNotFound) {
		t.Fatalf("failed preparation left a live directory entry: %v", err)
	}
	if err := removeTrigger(); err != nil {
		t.Fatal(err)
	}
	if created, err := worker.create(ctx, owner.ID, request, requestID, false); err != nil || !worker.LocalRoomActive(created.ID) {
		t.Fatalf("rolled-back world could not be opened again: %+v, %v", created, err)
	}
}

func TestPostgresRoomCreationDoesNotHoldRegistry(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	mode := Mode{Key: "slow-creation", Options: netcode.RoomOptions{Config: netcode.DefaultRoomConfig(),
		NewWorld: func([]byte) (netcode.World, error) {
			close(started)
			<-release
			return idleWorld{}, nil
		},
	}}
	_, worker, _, _ := roomTestHostsWithWorker(t, ctx, store, mode)
	owner, character := roomTestPlayer(t, ctx, store)
	other, err := worker.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Existing room", Mode: "listing"}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	request := roomdirectory.CreateRoom{Name: "Slow room", Mode: mode.Key}
	requestID := rand.Text()
	result := make(chan error, 1)
	go func() {
		_, err := worker.create(ctx, owner.ID, request, requestID, false)
		result <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := roomdirectory.New(store.db).ByRequest(ctx, owner.ID, requestID, request); !errors.Is(err, roomdirectory.ErrNotFound) {
		t.Fatalf("unfinished room was routable: %v", err)
	}
	if err := worker.retireLocalAccount(ctx, owner.ID); !errors.Is(err, ErrAccountDeletionPending) {
		t.Fatalf("account cleanup skipped its room in construction: %v", err)
	}
	joinCtx, stopJoin := context.WithTimeout(ctx, 2*time.Second)
	defer stopJoin()
	if grants, err := worker.Reserve(joinCtx, other.ID, []Character{character}); err != nil || len(grants) != 1 {
		t.Fatalf("construction blocked an unrelated reservation: %v", err)
	}
	if err := worker.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	resume()
	select {
	case err := <-result:
		if !errors.Is(err, netcode.ErrRoomLocked) {
			t.Fatalf("slow construction opened on a draining host: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := roomdirectory.New(store.db).ByRequest(ctx, owner.ID, requestID, request); !errors.Is(err, roomdirectory.ErrNotFound) {
		t.Fatalf("drain race left a directory entry: %v", err)
	}
}
