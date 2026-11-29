package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestPostgresMaintenanceSeparatesBlockedRewardsFromLeaseAndSettlement(t *testing.T) {
	store := testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 9*time.Second)
	defer stop()
	host := newDirectoryTestHost(t, rand.Text())
	if err := publishTestCluster(ctx, host, store, rand.Text()+rand.Text(), HostClusterOptions{}); err != nil {
		t.Fatal(err)
	}
	defer host.ReleaseHost(ctx)

	queue := NewRewardQueue(store, time.Second)
	api, err := NewAPI(store, host, APIOptions{
		Rewards:   queue,
		Templates: []CharacterTemplate{{Key: "vanguard", Name: "Vanguard", Initial: json.RawMessage("{}")}},
	})
	if err != nil {
		t.Fatal(err)
	}

	var previousLease time.Time
	if err := store.db.QueryRowContext(ctx, "SELECT lease_until FROM room_hosts WHERE id = $1", host.node.ID).Scan(&previousLease); err != nil {
		t.Fatal(err)
	}

	// Use a completed score tournament. Its settlement is independent of
	// battle rewards, which are unavailable until the lock below is released.
	contest := rand.Text()
	if _, err := store.db.ExecContext(ctx, `INSERT INTO tournaments
		(id, mode_key, name, starts_at, ends_at, reward_gold, reward_item, reward_qty, scoring, score_rule)
		VALUES ($1, 'arena', 'Independent settlement', statement_timestamp() - INTERVAL '2 minutes',
			statement_timestamp() - INTERVAL '1 minute', 1, '', 0, 'score', 'best')`, contest); err != nil {
		t.Fatal(err)
	}

	lock, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err := lock.ExecContext(ctx, "LOCK TABLE reward_outbox IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}

	host.admitMu.Lock()
	run, cancel := context.WithCancel(ctx)
	leaseDone := make(chan error, 1)
	leaseExited := make(chan struct{})
	jobsDone := make(chan struct{})
	go func() {
		defer close(leaseExited)
		leaseDone <- host.RunHostLease(run, api.logger)
	}()
	go func() {
		defer close(jobsDone)
		var workers sync.WaitGroup
		workers.Go(func() { host.RunMaintenance(run, api.logger) })
		workers.Go(func() { api.RunTournamentSettlements(run) })
		workers.Go(func() { api.RunRewardDelivery(run) })
		workers.Wait()
	}()
	defer func() {
		cancel()
		host.admitMu.Unlock()
		<-jobsDone
		<-leaseExited
	}()
	queue.wake <- struct{}{}

	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	sawRewardWaiter := false
	for {
		var renewed, settled bool
		var rewardWaiters int
		if err := store.db.QueryRowContext(ctx, `SELECT
			(SELECT lease_until > $2 FROM room_hosts WHERE id = $1),
			(SELECT settled_at IS NOT NULL FROM tournaments WHERE id = $3),
			(SELECT COUNT(*) FROM pg_locks WHERE relation = 'reward_outbox'::regclass AND NOT granted)`,
			host.node.ID, previousLease, contest).Scan(&renewed, &settled, &rewardWaiters); err != nil {
			t.Fatal(err)
		}
		if rewardWaiters > 1 {
			t.Fatalf("multiple reward attempts on the same host: %d", rewardWaiters)
		}
		sawRewardWaiter = sawRewardWaiter || rewardWaiters == 1
		if renewed && settled && sawRewardWaiter {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("isolated work stalled: renewed=%t settled=%t reward_waiter=%t", renewed, settled, sawRewardWaiter)
		case err := <-leaseDone:
			t.Fatalf("lease stopped while independent tasks were active: %v", err)
		case <-ticker.C:
		}
	}

	// The supervisor receives a terminal result independently of those same
	// workers when PostgreSQL fences this node's registration.
	if _, err := store.db.ExecContext(ctx, "DELETE FROM room_hosts WHERE id = $1", host.node.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-leaseDone:
		if !errors.Is(err, ErrHostLeaseExpired) || host.LeaseActive() {
			t.Fatalf("authority was not retired: active=%t, error=%v", host.LeaseActive(), err)
		}
	case <-ctx.Done():
		t.Fatal("fenced lease was not reported")
	}
}
