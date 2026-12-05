package backend

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func TestPostgresMatchGroupAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	key := "group-" + rand.Text()
	view := ModeView{Key: key, Capacity: 2}
	var step atomic.Int32
	inputs := make(chan MatchCandidateBatch, 8)
	unblocked := make(chan struct{})
	finished := make(chan struct{})
	policy := MatchPolicy{ConfirmationTimeout: 30 * time.Second,
		Group: func(_ context.Context, input MatchCandidateBatch) ([][]string, error) {
			inputs <- input
			switch step.Load() {
			case 1:
				a, b, c := input.Tickets[0].ID, input.Tickets[1].ID, input.Tickets[2].ID
				return [][]string{{a, b}, {b, c}}, nil
			case 2:
				<-unblocked
				close(finished)
				return [][]string{{input.Tickets[0].ID, input.Tickets[1].ID}}, nil
			case 3:
				return [][]string{
					{input.Tickets[0].ID, input.Tickets[1].ID},
					{input.Tickets[2].ID, input.Tickets[3].ID},
				}, nil
			}
			return nil, nil
		}}
	first, _, entry, worker := roomTestHostsWithWorker(t, ctx, store, useMatchPolicy(key, policy))
	a := entry.Config.Handler.(*API).matcher
	b := worker.Config.Handler.(*API).matcher
	players := make([]Session, 5)
	ids := make([]string, len(players))
	for i := range players {
		player, character := roomTestPlayer(t, ctx, store)
		players[i] = player
		status := submitMatchPolicy(t, ctx, entry, player, matchmaking.Request{Mode: key, CharacterID: character.ID})
		if status.State != "queued" {
			t.Fatalf("inline submission claimed a ticket: %+v", status)
		}
		ids[i] = status.ID
	}
	select {
	case <-inputs:
		t.Fatal("inline requests started the whole-queue policy")
	default:
	}
	if err := a.tickMode(ctx, view, 4); err != nil {
		t.Fatal(err)
	}
	inputForSweep := func() MatchCandidateBatch {
		t.Helper()
		select {
		case input := <-inputs:
			return input
		case <-ctx.Done():
			t.Fatalf("selector was not called: %v", ctx.Err())
			return MatchCandidateBatch{}
		}
	}
	initial := inputForSweep()
	list := func(input MatchCandidateBatch) []string {
		result := make([]string, len(input.Tickets))
		for index, ticket := range input.Tickets {
			result[index] = ticket.ID
		}
		return result
	}
	if initial.Mode != key || initial.MaxGroups != 4 || !slices.Equal(list(initial), ids) {
		t.Fatalf("first sweep: %+v", initial)
	}
	rotated := append(slices.Clone(ids[1:]), ids[0])
	step.Store(1)
	if err := b.tickMode(ctx, view, 4); !errors.Is(err, errMatchSelection) {
		t.Fatalf("overlapping group result: %v", err)
	}
	if actual := list(inputForSweep()); !slices.Equal(actual, rotated) {
		t.Fatalf("other host did not resume at the committed cursor: %v", actual)
	}
	step.Store(2)
	err := a.tickMode(ctx, view, 4)
	close(unblocked)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("non-cooperative policy did not time out: %v", err)
	}
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal("timed-out selector did not finish in the fixture")
	}
	if actual := list(inputForSweep()); !slices.Equal(actual, rotated) {
		t.Fatalf("invalid output advanced the cursor: %v", actual)
	}
	for i, player := range players {
		status := matchConfirmationStatus(t, ctx, worker, player)
		if status.ID != ids[i] || status.State != "queued" {
			t.Fatalf("invalid or timed-out result consumed a ticket: %+v", status)
		}
	}
	if err := first.ReleaseHost(ctx); err != nil {
		t.Fatal(err)
	}
	step.Store(3)
	if err := b.tickMode(ctx, view, 4); err != nil {
		t.Fatal(err)
	}
	if actual := list(inputForSweep()); !slices.Equal(actual, rotated) {
		t.Fatalf("timeout advanced the cursor: %v", actual)
	}
	batches := make([]string, len(players))
	for i, player := range players {
		status := matchConfirmationStatus(t, ctx, worker, player)
		if i == 0 {
			if status.ID != ids[0] || status.State != "queued" {
				t.Fatalf("unselected ticket changed: %+v", status)
			}
			continue
		}
		if status.ID != ids[i] || status.State != "confirming" || status.Confirmation == nil || status.Confirmation.Players != 2 {
			t.Fatalf("one sweep failed to form both groups: %+v", status)
		}
		batches[i] = status.Confirmation.ID
	}
	if batches[1] != batches[2] || batches[3] != batches[4] || batches[1] == batches[3] {
		t.Fatalf("confirmed parties do not match the selector's proposals: %v", batches)
	}
	step.Store(0)
	rooms := make([]string, len(players))
	for i := 1; i < len(players); i++ {
		confirmMatch(t, ctx, worker, players[i], ids[i], batches[i], true, http.StatusOK)
	}
	if err := b.tickMode(ctx, view, 4); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(players); i++ {
		status := matchConfirmationStatus(t, ctx, worker, players[i])
		if status.State != "matched" || status.Grant == nil || status.Grant.Ticket == "" {
			t.Fatalf("selected batch did not reach room admission: %+v", status)
		}
		rooms[i] = status.Grant.Room.ID
	}
	if rooms[1] != rooms[2] || rooms[3] != rooms[4] || rooms[1] == rooms[3] {
		t.Fatalf("grants point to wrong rooms: %v", rooms)
	}
}

func TestPostgresMatchGroupClaimRollsBackWhenLastTicketExpires(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	mode := "group-rollback-" + rand.Text()
	seedMatchLoad(t, ctx, store, mode, 4)
	matcher := &Matchmaker{db: store.db}
	tickets, err := matcher.queue().Candidates(ctx, mode, "")
	if err != nil || len(tickets) != 4 {
		t.Fatalf("load candidate snapshot: %v, %v", tickets, err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE match_tickets SET expires_at = statement_timestamp() - INTERVAL '1 second' WHERE id = $1`,
		tickets[3].ID); err != nil {
		t.Fatal(err)
	}
	resume := &matchmaking.QueuePosition{Created: tickets[1].Created, ID: tickets[1].ID}
	claimed, err := matcher.claimMatchGroups(ctx, [][]*matchmaking.Ticket{tickets[:2], tickets[2:]}, MatchPolicy{ConfirmationTimeout: time.Minute}, resume)
	if err != nil || claimed {
		t.Fatalf("claim should lose to expiry: %t, %v", claimed, err)
	}
	var untouched, notices int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM match_tickets
		WHERE mode_key = $1 AND match_state = 'queued' AND batch_id IS NULL AND confirm_until IS NULL`, mode).Scan(&untouched); err != nil || untouched != 4 {
		t.Fatalf("a prior group changed during rollback: %d, %v", untouched, err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM live_topics l
		JOIN match_ticket_members m ON l.topic = 'match:' || m.account_id
		JOIN match_tickets t ON m.ticket_id = t.id WHERE t.mode_key = $1`, mode).Scan(&notices); err != nil || notices != 0 {
		t.Fatalf("a rolled-back proposal reached a live topic: %d, %v", notices, err)
	}
	if position, err := matcher.queue().Position(ctx, mode); err != nil || position != nil {
		t.Fatalf("a rolled-back claim advanced the cursor: %+v, %v", position, err)
	}
}

func TestPostgresMatchPlacementReceiptRollsBackAcrossHosts(t *testing.T) {
	store, worker := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	mode := "receipt-rollback-" + rand.Text()
	seedMatchLoad(t, ctx, store, mode, 2)
	queue, other := matchmaking.New(store.db), matchmaking.New(worker.db)
	tickets, err := queue.Candidates(ctx, mode, "")
	if err != nil || len(tickets) != 2 {
		t.Fatalf("load candidates: %+v, %v", tickets, err)
	}
	if err := queue.Gate(ctx, matchmaking.GlobalGate, time.Second, func() error {
		return queue.BeginGroups(ctx, [][]*matchmaking.Ticket{tickets}, "allocating", 0, nil, nil)
	}); err != nil {
		t.Fatal(err)
	}
	// A second host retires one ticket before the first can commit its results.
	// The first UPDATE can succeed, but no receipt or live revision survives.
	if _, err := worker.db.ExecContext(ctx, `UPDATE match_tickets SET match_state = 'failed' WHERE id = $1`, tickets[1].ID); err != nil {
		t.Fatal(err)
	}
	var grants []admission.Grant
	for _, ticket := range tickets {
		grants = append(grants, admission.Grant{Character: ticket.Data.Members[0].Character,
			Ticket: rand.Text(), ExpiresAt: ticket.Expires.Add(-time.Second)})
	}
	expires, batch := tickets[0].Expires, tickets[0].Batch
	waits, err := queue.Complete(ctx, tickets, grants)
	if !errors.Is(err, matchmaking.ErrConflict) || len(waits) != 0 || tickets[0].State != "allocating" ||
		len(tickets[0].Data.Grants) != 0 || !tickets[0].Expires.Equal(expires) {
		t.Fatalf("rolled-back placement leaked a local result: %+v, waits=%v, %v", tickets[0], waits, err)
	}
	persisted, err := other.Candidates(ctx, mode, batch)
	if err != nil || len(persisted) != 1 || persisted[0].ID != tickets[0].ID || len(persisted[0].Data.Grants) != 0 {
		t.Fatalf("replacement observed rolled-back receipts: %+v, %v", persisted, err)
	}
	var notices int
	if err := worker.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM live_topics WHERE topic = $1",
		matchmaking.Topic(tickets[0].Data.Members[0].Account)).Scan(&notices); err != nil || notices != 0 {
		t.Fatalf("rolled-back placement notified a client: %d, %v", notices, err)
	}
}

func TestPostgresMatchGroupCandidateLimitAndModeIsolation(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	key := "group-cap-" + rand.Text()
	seedMatchLoad(t, ctx, store, key, matchmaking.MaxQueueLimit+1)
	seedMatchLoad(t, ctx, store, "different-"+rand.Text(), 1)
	var count atomic.Int32
	policy := MatchPolicy{Group: func(_ context.Context, input MatchCandidateBatch) ([][]string, error) {
		if input.Mode != key || input.MaxGroups != 4 {
			return nil, errMatchSelection
		}
		count.Store(int32(len(input.Tickets)))
		for _, candidate := range input.Tickets {
			if candidate.Region != "east" || !candidate.CreatedAt.Before(candidate.ExpiresAt) {
				return nil, errMatchSelection
			}
		}
		return nil, nil
	}}
	coordinator, _ := matchLoadHost(t, ctx, store, rand.Text()+rand.Text(), useMatchPolicy(key, policy))
	if err := coordinator.matcher.tickMode(ctx, ModeView{Key: key, Capacity: 2}, 4); err != nil || count.Load() != matchmaking.MaxQueueLimit {
		t.Fatalf("maximum queue sweep received %d candidates, want %d: %v", count.Load(), matchmaking.MaxQueueLimit, err)
	}
}
