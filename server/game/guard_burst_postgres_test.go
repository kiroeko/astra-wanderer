package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

// Set ASTRA_TEST_DROP_BURST_ROUNDS to opt in. From the repository root:
// python server/scripts/test_postgresql.py -- ./game -run=^TestPostgresGuardDropBurst$ -v
// Append /rooms-8$ to the test name to select just the eight-room case.
func TestPostgresGuardDropBurst(t *testing.T) {
	raw := os.Getenv("ASTRA_TEST_DROP_BURST_ROUNDS")
	if raw == "" {
		t.Skip("set ASTRA_TEST_DROP_BURST_ROUNDS and run with server/scripts/test_postgresql.py")
	}
	rounds, err := strconv.Atoi(raw)
	if err != nil || rounds < 1 || rounds > 1000 {
		t.Fatal("ASTRA_TEST_DROP_BURST_ROUNDS must be between 1 and 1000")
	}
	store := testStore(t)
	service := &Service{Store: store}
	ctx := t.Context()
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: "burst", Password: rand.Text()}, backend.Player)
	if err != nil {
		t.Fatal(err)
	}
	rule := exploration.Drop{Item: "ore", Quantity: 1, Experience: 1}
	for _, rooms := range []int{1, 8, 16, 32, 64} {
		t.Run(fmt.Sprintf("rooms-%d", rooms), func(t *testing.T) {
			prefix := "burst-" + rand.Text() + "-"
			batches := guardBurstFixtures(t, store, account.ID, prefix, rooms)
			commit := service.synchronousGuardDefeat(1, rule)
			var journal *outbox.Journal
			mode := os.Getenv("ASTRA_TEST_DROP_DELIVERY")
			if mode != "" {
				var options []outbox.BatchDelivery
				switch mode {
				case "journal-batch":
					options = append(options, outbox.BatchDelivery{Kind: GuardDropKind, Handle: service.PersistGuardDropBatch})
				case "journal":
				default:
					t.Fatalf("unknown ASTRA_TEST_DROP_DELIVERY %q", mode)
				}
				journal, err = outbox.Open(filepath.Join(t.TempDir(), "effects.db"), map[string]outbox.Handler{GuardDropKind: service.PersistGuardDrops}, backend.DefaultRewardCommitTimeout, rooms*(rounds+4), options...)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := journal.Close(); err != nil {
						t.Error(err)
					}
				})
				commit = GuardDropCommitter(journal.Submit, 1, &exploration.Layout{Key: "expedition", Drop: &rule})
			}
			drain := func() {
				if journal == nil {
					return
				}
				deadline, cancel := context.WithTimeout(ctx, time.Minute*3)
				defer cancel()
				for _, b := range batches {
					if err := journal.WaitScope(deadline, b.Room); err != nil {
						t.Fatalf("drain: %v (%+v)", err, journal.Stats())
					}
				}
			}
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
			drain()
			connections := func() uint64 {
				var count uint64
				if err := store.DB().QueryRowContext(ctx, "SELECT sessions FROM pg_stat_database WHERE datname = current_database()").Scan(&count); err != nil {
					t.Fatal(err)
				}
				return count
			}
			beforeConnections := connections()
			before := store.DB().Stats()
			samples := make([]time.Duration, 0, rooms*rounds)
			started := time.Now()
			maxPending := 0
			for i := range rounds {
				samples = append(samples, runWave(netcode.Tick(warmups+i+1))...)
				if journal != nil {
					maxPending = max(maxPending, journal.Stats().Pending)
				}
			}
			lastAcceptance := time.Now()
			drain()
			t.Logf("delivery=%s accept_window=%v drain_after_final_wave=%v delivered_rooms_per_second=%.2f largest_post_wave_pending=%d", mode, lastAcceptance.Sub(started), time.Since(lastAcceptance), float64(len(samples))/time.Since(started).Seconds(), maxPending)
			after := store.DB().Stats()
			newConnections := connections() - beforeConnections
			slices.Sort(samples)
			percentile := func(p int) time.Duration { return samples[(len(samples)*p-1)/100] }
			overBudget := 0
			for _, sample := range samples {
				if sample > time.Second/60 {
					overBudget++
				}
			}
			t.Logf("rooms=%d waves=%d transactions=%d p50=%s p95=%s p99=%s max=%s over_60hz_budget=%d pool_wait_count=%d pool_wait_duration=%s postgres_new_sessions=%d",
				rooms, rounds, len(samples), percentile(50), percentile(95), percentile(99), samples[len(samples)-1], overBudget,
				after.WaitCount-before.WaitCount, after.WaitDuration-before.WaitDuration, newConnections)
			var count, characters int
			if err := store.DB().QueryRowContext(ctx, "SELECT COUNT(*), COUNT(DISTINCT character_id) FROM exploration_drops WHERE room_id LIKE $1", prefix+"%").Scan(&count, &characters); err != nil {
				t.Fatal(err)
			}
			if want := (warmups + rounds) * rooms * 8; count != want || characters != rooms*8 {
				t.Fatalf("committed %d drops for %d characters, want %d for %d", count, characters, want, rooms*8)
			}
		})
	}
}

func guardBurstFixtures(t *testing.T, store *backend.Store, account, prefix string, rooms int) []netcode.RoomEvents {
	t.Helper()
	ctx := t.Context()
	batches := make([]netcode.RoomEvents, rooms)
	// Seed independent character rows in one setup transaction. Each room
	// keeps the same eight beneficiaries throughout its measured waves.
	_, err := backend.InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
		for i := range batches {
			room := fmt.Sprintf("%s%d", prefix, i)
			var actors []netcode.ActorID
			var members []netcode.RoomMember
			for j := range 8 {
				id := rand.Text()
				_, err := tx.ExecContext(ctx, "INSERT INTO characters (id, account_id, name, template_key, save_data) VALUES ($1, $2, $3, 'vanguard', '{}'::jsonb)", id, account, id)
				if err != nil {
					return struct{}{}, err
				}
				actor := netcode.ActorID(j + 1)
				actors = append(actors, actor)
				members = append(members, netcode.RoomMember{Actor: actor, Principal: id})
			}
			batches[i] = netcode.RoomEvents{Room: room, Epoch: 1, Members: members,
				Events: []netcode.WorldEvent{exploration.GuardDefeatEvent(netcode.WorldEvent{Kind: 1, Target: 100}, exploration.Point{X: 5}, actors[0], actors)}}
		}
		return struct{}{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return batches
}
