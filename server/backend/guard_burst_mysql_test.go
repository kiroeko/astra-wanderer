package backend

import (
	"crypto/rand"
	"database/sql"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/gameplay/exploration"
	"github.com/kiroeko/astra-wanderer/server/netcode"
)

// Set ASTRA_TEST_DROP_BURST_ROUNDS to opt in. From the repository root:
// python server/scripts/test_mysql.py -- ./backend -run=^TestMySQLGuardDropBurst$ -v
// Append /rooms-8$ to the test name to select just the eight-room case.
func TestMySQLGuardDropBurst(t *testing.T) {
	raw := os.Getenv("ASTRA_TEST_DROP_BURST_ROUNDS")
	if raw == "" {
		t.Skip("set ASTRA_TEST_DROP_BURST_ROUNDS and run with server/scripts/test_mysql.py")
	}
	rounds, err := strconv.Atoi(raw)
	if err != nil || rounds < 1 || rounds > 1000 {
		t.Fatal("ASTRA_TEST_DROP_BURST_ROUNDS must be between 1 and 1000")
	}
	store := testStore(t)
	ctx := t.Context()
	account, err := store.CreateAccount(ctx, strings.ToLower(rand.Text())+"@example.test", "burst", rand.Text(), Player)
	if err != nil {
		t.Fatal(err)
	}
	commit := NewRewardQueue(store, DefaultRewardCommitTimeout).OnGuardDefeat(1, exploration.Drop{Item: "ore", Quantity: 1, Experience: 1})
	for _, rooms := range []int{1, 8, 16, 32, 64} {
		t.Run(fmt.Sprintf("rooms-%d", rooms), func(t *testing.T) {
			prefix := "burst-" + rand.Text() + "-"
			batches := guardBurstFixtures(t, store, account.ID, prefix, rooms)
			const warmups = 3
			runWave := func(tick netcode.Tick) []time.Duration {
				var ready, done sync.WaitGroup
				ready.Add(rooms)
				done.Add(rooms)
				start := make(chan struct{})
				latency := make([]time.Duration, rooms)
				errs := make([]error, rooms)
				for i, batch := range batches {
					batch.Tick, batch.OccurredAt = tick, time.Now().UTC()
					go func() {
						defer done.Done()
						ready.Done()
						<-start
						begin := time.Now()
						errs[i] = commit(ctx, batch)
						latency[i] = time.Since(begin)
					}()
				}
				ready.Wait()
				close(start)
				done.Wait()
				for i, err := range errs {
					if err != nil {
						t.Fatalf("wave %d, room %d: %v", tick, i, err)
					}
				}
				return latency
			}
			for i := range warmups {
				runWave(netcode.Tick(i + 1))
			}
			connections := func() uint64 {
				var name string
				var count uint64
				if err := store.db.QueryRowContext(ctx, "SHOW GLOBAL STATUS LIKE 'Connections'").Scan(&name, &count); err != nil {
					t.Fatal(err)
				}
				return count
			}
			beforeConnections := connections()
			before := store.db.Stats()
			samples := make([]time.Duration, 0, rooms*rounds)
			for i := range rounds {
				samples = append(samples, runWave(netcode.Tick(warmups+i+1))...)
			}
			after := store.db.Stats()
			newConnections := connections() - beforeConnections
			slices.Sort(samples)
			percentile := func(p int) time.Duration { return samples[(len(samples)*p-1)/100] }
			overBudget := 0
			for _, sample := range samples {
				if sample > time.Second/60 {
					overBudget++
				}
			}
			t.Logf("rooms=%d waves=%d transactions=%d p50=%s p95=%s p99=%s max=%s over_60hz_budget=%d pool_wait_count=%d pool_wait_duration=%s mysql_new_connections=%d",
				rooms, rounds, len(samples), percentile(50), percentile(95), percentile(99), samples[len(samples)-1], overBudget,
				after.WaitCount-before.WaitCount, after.WaitDuration-before.WaitDuration, newConnections)
			var count, characters int
			if err := store.db.QueryRowContext(ctx, "SELECT COUNT(*), COUNT(DISTINCT character_id) FROM exploration_drops WHERE room_id LIKE ?", prefix+"%").Scan(&count, &characters); err != nil {
				t.Fatal(err)
			}
			if want := (warmups + rounds) * rooms * 8; count != want || characters != rooms*8 {
				t.Fatalf("committed %d drops for %d characters, want %d for %d", count, characters, want, rooms*8)
			}
		})
	}
}

func guardBurstFixtures(t *testing.T, store *Store, account, prefix string, rooms int) []netcode.RoomEvents {
	t.Helper()
	ctx := t.Context()
	batches := make([]netcode.RoomEvents, rooms)
	// Seed independent character rows in one setup transaction. Each room
	// keeps the same eight beneficiaries throughout its measured waves.
	_, err := withTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
		for i := range batches {
			room := fmt.Sprintf("%s%d", prefix, i)
			var actors []netcode.ActorID
			var members []netcode.RoomMember
			for j := range 8 {
				id := rand.Text()
				_, err := tx.ExecContext(ctx, "INSERT INTO characters (id, account_id, name, template_key, save_data) VALUES (?, ?, ?, 'vanguard', JSON_OBJECT())", id, account, id)
				if err != nil {
					return struct{}{}, err
				}
				actor := netcode.ActorID(j + 1)
				actors = append(actors, actor)
				members = append(members, netcode.RoomMember{Actor: actor, Principal: id})
			}
			batches[i] = netcode.RoomEvents{Room: room, Epoch: 1, Members: members,
				Events: []netcode.WorldEvent{{Kind: 1, Target: 100, Payload: exploration.DefeatPayload(exploration.Point{X: 5}, actors)}}}
		}
		return struct{}{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return batches
}
