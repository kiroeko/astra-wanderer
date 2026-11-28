package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func TestPostgresMatchSchedulerUsesDurableConfirmationAcrossRoles(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	key := rand.Text() + rand.Text()
	modeKey := rand.Text()
	worker, _ := placementTestHost(t, ctx, store, key, HostClusterOptions{}, 8, 8, useMatchPolicy(modeKey, MatchPolicy{}))
	_, gateway := placementTestHost(t, ctx, store, key, HostClusterOptions{}, 8, 8, useMatchPolicy(rand.Text(), MatchPolicy{}))
	var calls atomic.Int32
	mode := useMatchPolicy(modeKey, MatchPolicy{
		ConfirmationTimeout: 8 * time.Second,
		OnGroupReady: func(_ context.Context, _ MatchBatchView) (MatchRoomPlan, error) {
			calls.Add(1)
			return MatchRoomPlan{RoomName: "Coordinator planned match"}, nil
		},
	})
	coordinator, err := NewRooms(nil, Node{ID: rand.Text(), API: "http://127.0.0.1:7980", Role: NodeMatchmaker}, []Mode{mode})
	if err != nil {
		t.Fatal(err)
	}
	if err := coordinator.EnableCluster(ctx, store, key, HostClusterOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := coordinator.ReleaseHost(cleanup); err != nil {
			t.Errorf("release coordinator: %v", err)
		}
	})
	api, err := NewAPI(store, coordinator, APIOptions{Templates: []CharacterTemplate{
		{Key: "fixture", Name: "Fixture", Initial: json.RawMessage(`{}`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	startScheduler := func() func() {
		run, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			api.RunMatchmaking(run)
		}()
		t.Cleanup(stop)
		return func() {
			t.Helper()
			stop()
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("match scheduler did not stop before the test deadline")
			}
		}
	}
	waitFor := func(account, state string) MatchStatus {
		t.Helper()
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			current, err := api.matcher.Current(ctx, account)
			if err != nil {
				t.Fatal(err)
			}
			if current.State == state {
				return current
			}
			select {
			case <-ctx.Done():
				t.Fatalf("ticket %s stayed %q while waiting for %q", current.ID, current.State, state)
			case <-ticker.C:
			}
		}
	}

	first, firstCharacter := roomTestPlayer(t, ctx, store)
	second, secondCharacter := roomTestPlayer(t, ctx, store)
	a, err := api.matcher.submit(ctx, first.Identity, MatchRequest{Mode: modeKey, CharacterID: firstCharacter.ID})
	if err != nil || a.State != "queued" {
		t.Fatalf("submit without scheduler: %+v, %v", a, err)
	}
	b, err := api.matcher.submit(ctx, second.Identity, MatchRequest{Mode: modeKey, CharacterID: secondCharacter.ID})
	if err != nil || b.State != "queued" {
		t.Fatalf("second submit did not defer grouping: %+v, %v", b, err)
	}
	stop := startScheduler()
	proposal := waitFor(first.ID, "confirming")
	stop()
	if proposal.Confirmation == nil {
		t.Fatal("scheduler did not issue a confirmation")
	}
	for _, vote := range []struct {
		player Session
		ticket string
	}{{first, a.ID}, {second, b.ID}} {
		confirmMatch(t, ctx, gateway, vote.player, vote.ticket, proposal.Confirmation.ID, true, http.StatusOK)
	}
	persisted := loadMatchPolicyTicket(t, ctx, gateway, second)
	if persisted.State != "preparing" || persisted.Batch != proposal.Confirmation.ID || calls.Load() != 0 {
		t.Fatalf("confirmation on a node without the mode changed the coordinator's plan: %+v", persisted)
	}

	stop = startScheduler()
	defer stop()
	left, right := waitFor(first.ID, "matched"), waitFor(second.ID, "matched")
	if left.Grant == nil || right.Grant == nil || left.ID != a.ID || right.ID != b.ID ||
		left.Grant.Room.Node.ID != worker.node.ID || left.Grant.Room.ID != right.Grant.Room.ID ||
		left.Grant.Room.Name != "Coordinator planned match" || left.Grant.Ticket == right.Grant.Ticket ||
		calls.Load() != 1 {
		t.Fatalf("scheduler did not complete the original batch on the room worker: %+v, %+v", left, right)
	}
}
