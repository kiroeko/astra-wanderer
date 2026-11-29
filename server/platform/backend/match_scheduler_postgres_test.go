package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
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
		OnGroupReady: func(_ context.Context, _ MatchBatchView) (matchmaking.RoomPlan, error) {
			calls.Add(1)
			return matchmaking.RoomPlan{RoomName: "Coordinator planned match"}, nil
		},
	})
	coordinator, err := NewRooms(nil, roomdirectory.Node{ID: rand.Text(), API: "http://127.0.0.1:7980", Role: roomdirectory.NodeMatchmaker}, []Mode{mode})
	if err != nil {
		t.Fatal(err)
	}
	if err := publishTestCluster(ctx, coordinator, store, key, HostClusterOptions{}); err != nil {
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
			api.Matchmaker().Run(run)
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
	waitFor := func(account, state string) matchmaking.Status {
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
	a, err := api.matcher.Submit(ctx, first.Identity, matchmaking.Request{Mode: modeKey, CharacterID: firstCharacter.ID})
	if err != nil || a.State != "queued" {
		t.Fatalf("submit without scheduler: %+v, %v", a, err)
	}
	b, err := api.matcher.Submit(ctx, second.Identity, matchmaking.Request{Mode: modeKey, CharacterID: secondCharacter.ID})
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

func TestPostgresMatchSchedulerBalancesConfirmedBacklogAndFreshGroups(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	key := rand.Text() + rand.Text()
	mode := useMatchPolicy(rand.Text(), MatchPolicy{ConfirmationTimeout: 30 * time.Second})
	worker, _ := placementTestHost(t, ctx, store, key, HostClusterOptions{}, 8, 16, mode)
	api, entry := matchLoadHost(t, ctx, store, key, mode)
	match := api.matcher
	view := ModeView{Key: mode.Key, Capacity: 2}

	type player struct {
		session Session
		request matchmaking.Request
		ticket  string
	}
	submitPair := func() [2]player {
		t.Helper()
		var pair [2]player
		labels := map[string]string{"phase": rand.Text()}
		for i := range pair {
			session, character := roomTestPlayer(t, ctx, store)
			request := matchmaking.Request{Mode: mode.Key, CharacterID: character.ID, Labels: labels}
			status := submitMatchPolicy(t, ctx, entry, session, request)
			if status.State != "queued" {
				t.Fatalf("submission made progress before the sweep: %+v", status)
			}
			pair[i] = player{session, request, status.ID}
		}
		return pair
	}
	proposal := func(pair [2]player) string {
		t.Helper()
		left := matchConfirmationStatus(t, ctx, entry, pair[0].session)
		right := matchConfirmationStatus(t, ctx, entry, pair[1].session)
		if left.ID != pair[0].ticket || right.ID != pair[1].ticket || left.Confirmation == nil ||
			right.Confirmation == nil || left.Confirmation.ID != right.Confirmation.ID {
			t.Fatalf("fresh pair did not form its own proposal: %+v / %+v", left, right)
		}
		return left.Confirmation.ID
	}
	retryAt := func(batch string) time.Time {
		t.Helper()
		var at time.Time
		if err := store.db.QueryRowContext(ctx, `SELECT min(retry_at) FROM match_tickets WHERE batch_id = $1`, batch).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	setSupply := func(available bool) {
		t.Helper()
		if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET accepts_rooms = $1 WHERE id = $2`,
			available, worker.node.ID); err != nil {
			t.Fatal(err)
		}
	}

	var backlog [matchModeBurst][2]player
	var batches [matchModeBurst]string
	for i := range backlog {
		backlog[i] = submitPair()
		if err := match.tickMode(ctx, view, matchModeBurst); err != nil {
			t.Fatal(err)
		}
		batches[i] = proposal(backlog[i])
	}
	var originalRetry [matchModeBurst]time.Time
	for i, pair := range backlog {
		for _, player := range pair {
			confirmMatch(t, ctx, entry, player.session, player.ticket, batches[i], true, http.StatusOK)
		}
		originalRetry[i] = retryAt(batches[i])
	}
	fresh := [2][2]player{submitPair(), submitPair()}

	setSupply(false)
	if err := match.tickMode(ctx, view, matchModeBurst); !errors.Is(err, netcode.ErrRoomLocked) {
		t.Fatalf("the unavailable room worker should delay confirmed placements: %v", err)
	}
	for _, pair := range fresh {
		proposal(pair) // Confirmed backlog must leave room for both newly queued groups.
	}
	for i, batch := range batches {
		after := retryAt(batch)
		if i < 2 && after.Before(originalRetry[i].Add(2*time.Second)) || i >= 2 && !after.Equal(originalRetry[i]) {
			t.Fatalf("recovery consumed the wrong slots or lost its retry delay: batch %d, %s -> %s", i, originalRetry[i], after)
		}
	}
	due, err := match.queue().DueBatches(ctx, mode.Key, matchModeBurst)
	if err != nil || !slices.Equal(due, batches[2:]) {
		t.Fatalf("only never-attempted batches should still be due: %v, %v", due, err)
	}

	setSupply(true)
	for _, batch := range batches {
		flushMatchRetry(t, ctx, store, batch)
	}
	if err := match.tickMode(ctx, view, matchModeBurst); err != nil {
		t.Fatal(err)
	}
	rooms := make(map[string]struct{}, len(backlog))
	for i, pair := range backlog {
		var room string
		var tickets [2]string
		for j, player := range pair {
			status := matchConfirmationStatus(t, ctx, entry, player.session)
			persisted := loadMatchPolicyTicket(t, ctx, entry, player.session)
			if status.State != "matched" || status.ID != player.ticket || status.Grant == nil ||
				status.Grant.Room.Node.ID != worker.node.ID || status.Grant.Character != player.request.CharacterID ||
				persisted.Batch != batches[i] {
				t.Fatalf("one sweep failed to restore the original batch %d participant %d: %+v", i, j, status)
			}
			if j == 0 {
				room = status.Grant.Room.ID
			} else if room != status.Grant.Room.ID {
				t.Fatalf("participants in batch %d got separate rooms", i)
			}
			tickets[j] = status.Grant.Ticket
			replay := submitMatchPolicy(t, ctx, entry, player.session, player.request)
			if replay.Grant == nil || replay.ID != status.ID || replay.Grant.Ticket != tickets[j] {
				t.Fatalf("replay changed the stored grant in batch %d: %+v", i, replay)
			}
		}
		if tickets[0] == tickets[1] {
			t.Fatalf("batch %d issued one shared ticket", i)
		}
		rooms[room] = struct{}{}
	}
	var assigned int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM hosted_rooms
		WHERE host_id = $1 AND mode_key = $2 AND request_id LIKE 'match-%'`, worker.node.ID, mode.Key).Scan(&assigned); err != nil ||
		len(rooms) != len(backlog) || assigned != len(backlog) {
		t.Fatalf("recovery did not issue one durable room per batch: rooms=%d, directory=%d, %v", len(rooms), assigned, err)
	}
}
