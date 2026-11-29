package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func useMatchPolicy(key string, policy MatchPolicy) Mode {
	config := netcode.DefaultRoomConfig()
	config.MaxPlayers = 2
	return Mode{Key: key, Labels: []string{"phase"}, StringProperties: map[string][]string{"build": nil},
		Options:     netcode.RoomOptions{Config: config, NewWorld: func([]byte) (netcode.World, error) { return idleWorld{}, nil }},
		Matchmaking: policy}
}

func submitMatchPolicy(t *testing.T, ctx context.Context, host *httptest.Server, player Session, request matchmaking.Request) matchmaking.Status {
	t.Helper()
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	var status matchmaking.Status
	roomTestRequest(t, ctx, host, http.MethodPost, "/v1/matchmaking", player.AccessToken, string(body), http.StatusCreated, &status)
	return status
}

func loadMatchPolicyTicket(t *testing.T, ctx context.Context, host *httptest.Server, player Session) *matchmaking.Ticket {
	t.Helper()
	ticket, _, err := host.Config.Handler.(*API).matcher.queue().TicketFor(ctx, player.ID)
	if err != nil || ticket == nil {
		t.Fatalf("ticket unavailable: %v", err)
	}
	return ticket
}

func flushMatchRetry(t *testing.T, ctx context.Context, store *Store, batch string) {
	t.Helper()
	if _, err := store.db.ExecContext(ctx, `UPDATE match_tickets SET retry_at = statement_timestamp() WHERE batch_id = $1`, batch); err != nil {
		t.Fatal(err)
	}
}

func expectMatchTick(t *testing.T, ctx context.Context, matcher *Matchmaker, want error) {
	t.Helper()
	retry := time.NewTicker(5 * time.Millisecond)
	defer retry.Stop()
	for {
		err := matcher.Tick(ctx)
		if errors.Is(err, want) {
			return
		}
		if err != nil {
			t.Fatalf("want matcher tick error %v, got %v", want, err)
		}
		// Another test package can hold the database's advisory lock.
		// A nonblocking Tick with no lock is allowed to return nil.
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for matcher tick error %v: %v", want, ctx.Err())
		case <-retry.C:
		}
	}
}

func TestPostgresMatchPolicyAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const mode = "policy-test"
	var calls atomic.Int32
	type batchRecord struct {
		id, mode string
		tickets  []string
	}
	observed := make(chan batchRecord, 3)
	policy := MatchPolicy{
		Compare: func(_ context.Context, candidate MatchTicketView, group MatchGroupView) bool {
			mine, ok := candidate.StringProperty("build")
			theirs, hasBuild := group.Ticket(0).StringProperty("build")
			return ok && hasBuild && mine == theirs
		},
		OnGroupReady: func(_ context.Context, group MatchBatchView) (matchmaking.RoomPlan, error) {
			record := batchRecord{id: group.ID, mode: group.Mode}
			for _, ticket := range group.Tickets {
				record.tickets = append(record.tickets, ticket.ID)
			}
			observed <- record
			if calls.Add(1) == 1 {
				return matchmaking.RoomPlan{}, errors.New("temporary fixture readiness error")
			}
			return matchmaking.RoomPlan{RoomName: "Policy arena"}, nil
		},
	}
	entryRooms, workerRooms, entry, worker := roomTestHostsWithWorker(t, ctx, store, useMatchPolicy(mode, policy))
	anchor, anchorCharacter := roomTestPlayer(t, ctx, store)
	incompatible, incompatibleCharacter := roomTestPlayer(t, ctx, store)
	peer, peerCharacter := roomTestPlayer(t, ctx, store)
	phase := rand.Text()
	request := func(character Character, build string) matchmaking.Request {
		return matchmaking.Request{Mode: mode, CharacterID: character.ID, StringProperties: map[string]string{"build": build},
			Labels: map[string]string{"phase": phase}}
	}
	first := submitMatchPolicy(t, ctx, entry, anchor, request(anchorCharacter, "new"))
	other := submitMatchPolicy(t, ctx, worker, incompatible, request(incompatibleCharacter, "old"))
	if first.State != "queued" || other.State != "queued" || calls.Load() != 0 {
		t.Fatal("custom comparison inserted an incompatible party")
	}
	second := submitMatchPolicy(t, ctx, entry, peer, request(peerCharacter, "new"))
	pending := loadMatchPolicyTicket(t, ctx, worker, anchor)
	if second.State != "queued" || pending.State != "preparing" || pending.Batch == "" ||
		pending.Data.RoomPlan != nil || calls.Load() != 1 {
		t.Fatalf("retryable readiness did not preserve the durable group: %+v / %+v", second, pending)
	}
	flushMatchRetry(t, ctx, store, pending.Batch)
	// Allow the plan to commit while every fixture host declines allocations.
	if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET accepts_rooms = FALSE WHERE id IN ($1, $2)`,
		entryRooms.node.ID, workerRooms.node.ID); err != nil {
		t.Fatal(err)
	}
	expectMatchTick(t, ctx, &worker.Config.Handler.(*API).matcher, netcode.ErrRoomLocked)
	committed := loadMatchPolicyTicket(t, ctx, entry, anchor)
	if committed.State != "allocating" || committed.Batch != pending.Batch || committed.Data.RoomPlan == nil ||
		committed.Data.RoomPlan.RoomName != "Policy arena" || calls.Load() != 2 {
		t.Fatalf("room planning was lost before reservation: %+v", committed)
	}
	a, b := <-observed, <-observed
	if a.id != pending.Batch || a.id != b.id || a.mode != mode || b.mode != mode ||
		!slices.Equal(a.tickets, []string{first.ID, second.ID}) || !slices.Equal(a.tickets, b.tickets) {
		t.Fatalf("the cross-host retry presented a different group: %+v %+v", a, b)
	}

	// Host selection is retried by both independent nodes but only the
	// worker is now eligible to create and reserve the room.
	flushMatchRetry(t, ctx, store, pending.Batch)
	if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET accepts_rooms = TRUE WHERE id = $1`, workerRooms.node.ID); err != nil {
		t.Fatal(err)
	}
	start, outcomes := make(chan struct{}), make(chan error, 2)
	for _, host := range []*httptest.Server{entry, worker} {
		go func() {
			<-start
			outcomes <- host.Config.Handler.(*API).matcher.Tick(ctx)
		}()
	}
	close(start)
	for range 2 {
		if err := <-outcomes; err != nil {
			t.Fatal(err)
		}
	}
	workerMatcher := &worker.Config.Handler.(*API).matcher
	if err := workerMatcher.tickMode(ctx, ModeView{Key: mode, Capacity: 2}, 2); err != nil {
		t.Fatal(err)
	}
	left := submitMatchPolicy(t, ctx, entry, anchor, request(anchorCharacter, "new"))
	right := submitMatchPolicy(t, ctx, worker, peer, request(peerCharacter, "new"))
	if left.ID != first.ID || right.ID != second.ID || left.State != "matched" || right.State != "matched" ||
		left.Grant == nil || right.Grant == nil || left.Grant.Room.Name != "Policy arena" ||
		left.Grant.Room.ID != right.Grant.Room.ID || left.Grant.Ticket == right.Grant.Ticket || calls.Load() != 2 {
		t.Fatalf("retry did not use the same committed match plan: %+v %+v", left, right)
	}
	var count int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM hosted_rooms WHERE mode_key = $1`, mode).Scan(&count); err != nil || count != 1 {
		t.Fatalf("duplicate match rooms after concurrent recovery: %d %v", count, err)
	}
	if stillQueued := loadMatchPolicyTicket(t, ctx, entry, incompatible); stillQueued.ID != other.ID || stillQueued.State != "queued" {
		t.Fatalf("custom-rejected ticket was replaced: %+v", stillQueued)
	}
}

func TestPostgresMatchPolicyCancelsTimedOutPreparation(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const mode = "policy-timeout"
	pause, finished := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(pause) }) }
	defer release()
	var attempts atomic.Int32
	batches := make(chan string, 3)
	ready := func(_ context.Context, group MatchBatchView) (matchmaking.RoomPlan, error) {
		batches <- group.ID
		if attempts.Add(1) == 1 {
			<-pause
			close(finished)
			return matchmaking.RoomPlan{RoomName: "Ignored late plan"}, nil
		}
		return matchmaking.RoomPlan{RoomName: "Replacement batch"}, nil
	}
	_, _, entry, worker := roomTestHostsWithWorker(t, ctx, store, useMatchPolicy(mode, MatchPolicy{OnGroupReady: ready}))
	first, firstCharacter := roomTestPlayer(t, ctx, store)
	second, secondCharacter := roomTestPlayer(t, ctx, store)
	a := matchmaking.Request{Mode: mode, CharacterID: firstCharacter.ID}
	b := matchmaking.Request{Mode: mode, CharacterID: secondCharacter.ID}
	initial := submitMatchPolicy(t, ctx, entry, first, a)
	held := submitMatchPolicy(t, ctx, entry, second, b)
	if held.State != "queued" || loadMatchPolicyTicket(t, ctx, worker, second).State != "preparing" || attempts.Load() != 1 {
		t.Fatal("non-cooperating hook retained the HTTP request or consumed the room")
	}
	oldBatch := <-batches
	path := "/v1/matchmaking/tickets/" + held.ID
	roomTestRequest(t, ctx, worker, http.MethodDelete, path, second.AccessToken, "", http.StatusNoContent, nil)
	roomTestRequest(t, ctx, entry, http.MethodDelete, "/v1/matchmaking/current", second.AccessToken, "", http.StatusNoContent, nil)
	remaining := loadMatchPolicyTicket(t, ctx, worker, first)
	if remaining.ID != initial.ID || remaining.Batch != "" || remaining.State != "queued" || !remaining.Expires.Equal(initial.ExpiresAt) {
		t.Fatalf("cancelling one preparation changed the peer's queue: %+v", remaining)
	}
	next := submitMatchPolicy(t, ctx, worker, second, b)
	if next.State != "matched" || next.Grant == nil || next.Grant.Room.Name != "Replacement batch" ||
		next.ID == held.ID || attempts.Load() != 2 {
		t.Fatalf("new selection did not use an independent ready batch: %+v", next)
	}
	if newBatch := <-batches; newBatch == oldBatch {
		t.Fatalf("a differently populated group reused the earlier batch id: %q", newBatch)
	}
	roomTestRequest(t, ctx, entry, http.MethodDelete, path, second.AccessToken, "", http.StatusNotFound, nil)
	release()
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var count int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM hosted_rooms WHERE mode_key = $1`, mode).Scan(&count); err != nil || count != 1 {
		t.Fatalf("the late hook result created an abandoned room: %d %v", count, err)
	}
}

func TestPostgresMatchPolicyPanicDoesNotBlockStockMode(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	namespace := rand.Text()
	compareMode, readyMode, stockMode := "a-panic-"+namespace, "b-panic-"+namespace, "z-stock-"+namespace
	_, _, entry, worker := roomTestHostsWithWorker(t, ctx, store,
		useMatchPolicy(compareMode, MatchPolicy{Compare: func(context.Context, MatchTicketView, MatchGroupView) bool {
			panic("fixture comparison panic")
		}}),
		useMatchPolicy(readyMode, MatchPolicy{OnGroupReady: func(context.Context, MatchBatchView) (matchmaking.RoomPlan, error) {
			panic("fixture readiness panic")
		}}),
		useMatchPolicy(stockMode, MatchPolicy{}))
	for _, fixture := range []struct{ mode, want string }{{compareMode, "queued"}, {readyMode, "failed"}} {
		a, first := roomTestPlayer(t, ctx, store)
		b, second := roomTestPlayer(t, ctx, store)
		submitMatchPolicy(t, ctx, entry, a, matchmaking.Request{Mode: fixture.mode, CharacterID: first.ID})
		last := submitMatchPolicy(t, ctx, worker, b, matchmaking.Request{Mode: fixture.mode, CharacterID: second.ID})
		if last.State != fixture.want || loadMatchPolicyTicket(t, ctx, entry, a).State != fixture.want {
			t.Fatalf("wrong policy panic result for %s: %+v", fixture.mode, last)
		}
	}
	player, character := roomTestPlayer(t, ctx, store)
	stock := submitMatchPolicy(t, ctx, entry, player, matchmaking.Request{Mode: stockMode, CharacterID: character.ID, MinPlayers: 1})
	if _, err := store.db.ExecContext(ctx, `UPDATE match_tickets SET created_at = statement_timestamp() - INTERVAL '9 seconds' WHERE id = $1`, stock.ID); err != nil {
		t.Fatal(err)
	}
	expectMatchTick(t, ctx, &worker.Config.Handler.(*API).matcher, errMatchPolicyPanic)
	var status matchmaking.Status
	roomTestRequest(t, ctx, entry, http.MethodGet, "/v1/matchmaking/current", player.AccessToken,
		"", http.StatusOK, &status)
	if status.ID != stock.ID || status.State != "matched" || status.Grant == nil || status.Grant.Room.Mode != stockMode {
		t.Fatalf("a different mode's panic starved a stock queue: %+v", status)
	}
}

func TestPostgresMatchPolicyExistingRoomKeepsLabelAndOwnershipChecks(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const mode = "policy-existing"
	var chosen atomic.Pointer[string]
	policy := MatchPolicy{OnGroupReady: func(context.Context, MatchBatchView) (matchmaking.RoomPlan, error) {
		return matchmaking.RoomPlan{RoomID: *chosen.Load()}, nil
	}}
	_, workerRooms, entry, _ := roomTestHostsWithWorker(t, ctx, store, useMatchPolicy(mode, policy))
	roomOwner := roomTestSession(t, ctx, store, Player, "game")
	phase := rand.Text()
	room, err := workerRooms.create(ctx, roomOwner.ID, roomdirectory.CreateRoom{Name: "Existing round", Mode: mode, Labels: map[string]string{"phase": phase}}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	chosen.Store(&room.ID)
	for _, fixture := range []struct{ phase, want string }{{rand.Text(), "failed"}, {phase, "matched"}} {
		first, firstCharacter := roomTestPlayer(t, ctx, store)
		second, secondCharacter := roomTestPlayer(t, ctx, store)
		a := matchmaking.Request{Mode: mode, CharacterID: firstCharacter.ID, Labels: map[string]string{"phase": fixture.phase}}
		b := matchmaking.Request{Mode: mode, CharacterID: secondCharacter.ID, Labels: map[string]string{"phase": fixture.phase}}
		submitMatchPolicy(t, ctx, entry, first, a)
		result := submitMatchPolicy(t, ctx, entry, second, b)
		if result.State != fixture.want {
			t.Fatalf("existing target did not enforce the original label restrictions: %+v", result)
		}
		if fixture.want == "matched" && (result.Grant == nil || result.Grant.Room.ID != room.ID) {
			t.Fatalf("the validated proposal lost its requested existing room: %+v", result)
		}
		current, err := workerRooms.lookup(ctx, room.ID)
		if err != nil || current.Owner != roomOwner.ID {
			t.Fatalf("an existing room was closed or reassigned by a hook: %+v %v", current, err)
		}
	}
}
