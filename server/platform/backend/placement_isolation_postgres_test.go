package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/accesschanges"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresUnrelatedRoomAdmitsDuringSeatTransition(t *testing.T) {
	for _, transition := range []string{"claim", "reap"} {
		t.Run(transition, func(t *testing.T) {
			store := testPostgresStore(t)
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			host := newDirectoryTestHost(t, rand.Text())
			if err := publishTestCluster(ctx, host, store, rand.Text()+rand.Text(), HostClusterOptions{}); err != nil {
				t.Fatal(err)
			}
			host.store = store
			t.Cleanup(func() { _ = host.ReleaseHost(context.Background()) })
			go func() { _ = host.network.Run(ctx) }()
			_, first := roomTestPlayer(t, ctx, store)
			_, second := roomTestPlayer(t, ctx, store)
			a, err := host.Create(ctx, first.AccountID, roomdirectory.CreateRoom{Mode: "arena", Name: "Blocked seat"}, rand.Text())
			if err != nil {
				t.Fatal(err)
			}
			b, err := host.Create(ctx, second.AccountID, roomdirectory.CreateRoom{Mode: "arena", Name: "Independent room"}, rand.Text())
			if err != nil {
				t.Fatal(err)
			}
			lockQuery, lockID := `SELECT pg_backend_pid() FROM accounts WHERE id = $1 FOR UPDATE`, first.AccountID
			work := func() error {
				_, err := host.Reserve(ctx, a.ID, []Character{first})
				return err
			}
			if transition == "reap" {
				if _, err := host.Reserve(ctx, a.ID, []Character{first}); err != nil {
					t.Fatal(err)
				}
				room, _ := host.localRoom(a.ID)
				if err := room.Leave(ctx, first.ID); err != nil {
					t.Fatal(err)
				}
				lockQuery, lockID = `SELECT pg_backend_pid() FROM hosted_seats WHERE character_id = $1 FOR UPDATE`, first.ID
				work = func() error { return host.Reap(ctx) }
			}
			block, err := store.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer block.Rollback()
			var blocker int
			if err := block.QueryRowContext(ctx, lockQuery, lockID).Scan(&blocker); err != nil {
				t.Fatal(err)
			}
			finished := make(chan error, 1)
			go func() { finished <- work() }()
			waitForSeatTransaction(t, ctx, store, blocker, finished)
			admit, stop := context.WithTimeout(ctx, 2*time.Second)
			grants, err := host.Reserve(admit, b.ID, []Character{second})
			stop()
			if err != nil || len(grants) != 1 || grants[0].Room.ID != b.ID || grants[0].Room.Node.ID != host.node.ID {
				t.Fatalf("independent room could not admit while %s was blocked: %v, %v", transition, grants, err)
			}
			if transition == "claim" {
				if _, err := InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
					if _, err := tx.ExecContext(ctx, `UPDATE accounts SET room_access_generation = room_access_generation + 1 WHERE id = $1`, second.AccountID); err != nil {
						return struct{}{}, err
					}
					return struct{}{}, accesschanges.RecordTx(ctx, tx, second.AccountID)
				}); err != nil {
					t.Fatal(err)
				}
				sweep, stopSweep := context.WithTimeout(ctx, 2*time.Second)
				err := host.reapRoomAccess(sweep)
				stopSweep()
				if err != nil || host.placementOf(second.ID).room != nil {
					t.Fatalf("room access sweep did not retire the unrelated revoked seat: %v", err)
				}
			}
			if err := block.Rollback(); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-finished:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}

func waitForSeatTransaction(t *testing.T, ctx context.Context, store *Store, blocker int, finished <-chan error) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		var waiting bool
		if err := store.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND $1::integer = ANY(pg_blocking_pids(pid)))`, blocker).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		select {
		case err := <-finished:
			t.Fatalf("seat transition finished before reaching the database lock: %v", err)
		case <-tick.C:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}
