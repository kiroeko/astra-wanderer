package backend

import (
	"bufio"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func TestPostgresMatchHotQueueAcrossWindows(t *testing.T) {
	store, otherStore := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	key := rand.Text() + rand.Text()
	mode := useMatchPolicy("loaded-"+rand.Text(), MatchPolicy{})
	mode.NumericProperties = []string{"rating"}
	room, roomHTTP := placementTestHost(t, ctx, store, key, HostClusterOptions{}, 24, 96, mode)
	first, firstHTTP := matchLoadHost(t, ctx, store, key, mode)
	second, secondHTTP := matchLoadHost(t, ctx, otherStore, key, mode)
	roomAPI := roomHTTP.Config.Handler.(*API)
	go roomAPI.RunLive(ctx)
	go second.RunLive(ctx)
	var maintenance sync.WaitGroup
	defer func() {
		cancel()
		maintenance.Wait()
	}()
	for _, host := range []*API{roomAPI, first, second} {
		maintenance.Go(func() { host.rooms.RunMaintenance(ctx, host.logger) })
		maintenance.Go(func() {
			if err := host.rooms.RunHostLease(ctx, host.logger); err != nil {
				t.Error(err)
			}
		})
	}
	setMatchLoadQueueLimit(t, ctx, store, 1200)

	const noise = 1100
	var submits []time.Duration
	submit := func(host *httptest.Server, rating float64) matchLoadPlayer {
		t.Helper()
		player := submitMatchLoadPlayer(t, ctx, store, host, mode.Key, rating, true)
		submits = append(submits, player.submitTime)
		return player
	}
	old := submit(firstHTTP, noise+1)
	// The eligible peer joins on the other side of the old 1024-ticket
	// window. The rest of the load and every measured player use one region
	// and one exact label partition, so a partition-only fix cannot pass.
	if _, err := store.db.ExecContext(ctx, `UPDATE match_tickets
		SET created_at = statement_timestamp() - INTERVAL '2 minutes' WHERE id = $1`, old.id); err != nil {
		t.Fatal(err)
	}
	seedMatchLoad(t, ctx, store, mode.Key, noise)
	groups := [][2]matchLoadPlayer{{old, submit(secondHTTP, noise+1)}}
	for i := range 7 {
		rating := float64(noise + 2 + i)
		groups = append(groups, [2]matchLoadPlayer{submit(firstHTTP, rating), submit(secondHTTP, rating)})
	}
	var cancellations []matchLoadPlayer
	for i := range 24 {
		cancellations = append(cancellations, submit(secondHTTP, float64(noise+50+i)))
	}

	type streamSample struct {
		player matchLoadPlayer
		host   *httptest.Server
		stream *bufio.Scanner
	}
	var subscribers []streamSample
	for _, pair := range groups {
		for i, player := range pair {
			other := []*httptest.Server{secondHTTP, roomHTTP}[i]
			subscribers = append(subscribers, streamSample{player, other, openMatchLoadStream(t, ctx, other, player.Session)})
		}
	}
	for _, watcher := range subscribers {
		if err := awaitMatchLoadEvent(watcher.stream, "matchmaking"); err != nil {
			t.Fatalf("waiting for queued topic baseline: %v", err)
		}
	}

	started := time.Now()
	matchContext, stop := context.WithCancel(ctx)
	var schedulers sync.WaitGroup
	defer func() {
		stop()
		schedulers.Wait()
	}()
	begin := make(chan struct{})
	for _, scheduler := range []*API{first, second} {
		schedulers.Go(func() {
			<-begin
			scheduler.Matchmaker().Run(matchContext)
		})
	}
	close(begin)
	observations := make(chan matchLoadObservation, len(subscribers))
	for index, watcher := range subscribers {
		go func() {
			for {
				if err := awaitMatchLoadEvent(watcher.stream, "matchmaking"); err != nil {
					observations <- matchLoadObservation{index: index, err: err}
					return
				}
				status, err := readMatchLoadStatus(ctx, watcher.host, watcher.player.Session)
				if err != nil || status.State != "queued" {
					observations <- matchLoadObservation{index, status, time.Since(started), err}
					return
				}
			}
		}()
	}
	var cancels []time.Duration
	for _, queued := range cancellations {
		started := time.Now()
		roomTestRequest(t, ctx, firstHTTP, http.MethodDelete, "/v1/matchmaking/tickets/"+queued.id,
			queued.AccessToken, "", http.StatusNoContent, nil)
		cancels = append(cancels, time.Since(started))
		if status := matchConfirmationStatus(t, ctx, secondHTTP, queued.Session); status.State != "idle" {
			t.Fatalf("cancelled ticket still visible across hosts: %+v", status)
		}
	}

	var notices []time.Duration
	matched := make([]matchmaking.Status, len(subscribers))
	for range subscribers {
		select {
		case update := <-observations:
			if update.err != nil || update.status.State != "matched" || update.status.ID != subscribers[update.index].player.id || update.status.Grant == nil {
				t.Fatalf("subscriber %d did not receive its allocation: %+v, %v", update.index, update.status, update.err)
			}
			matched[update.index] = update.status
			notices = append(notices, update.delay)
		case <-ctx.Done():
			t.Fatalf("queue stalled beyond 1024 old tickets: allocated %d / %d players: %v", len(notices), len(subscribers), ctx.Err())
		}
	}
	rooms := make(map[string]bool, len(groups))
	for i := range groups {
		left, right := matched[2*i].Grant, matched[2*i+1].Grant
		if left.Room.Node.ID != room.node.ID || left.Room.ID != right.Room.ID || left.Ticket == right.Ticket || rooms[left.Room.ID] {
			t.Fatalf("group %d did not get one independent room and two distinct grants: %+v / %+v", i, left, right)
		}
		rooms[left.Room.ID] = true
	}
	var stillQueued, publishedRooms, reservedSeats int
	if err := store.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM match_tickets WHERE mode_key = $1 AND match_state = 'queued'),
		(SELECT COUNT(*) FROM hosted_rooms WHERE mode_key = $1),
		(SELECT COUNT(*) FROM hosted_seats s JOIN hosted_rooms r ON r.id = s.room_id WHERE r.mode_key = $1)`, mode.Key).
		Scan(&stillQueued, &publishedRooms, &reservedSeats); err != nil || stillQueued != noise || publishedRooms != len(groups) || reservedSeats != len(subscribers) {
		t.Fatalf("expected unaffected noise and unique allocations: queued=%d rooms=%d seats=%d err=%v", stillQueued, publishedRooms, reservedSeats, err)
	}
	logMatchLoadLatency(t, "HTTP queue admission", submits)
	logMatchLoadLatency(t, "HTTP cancellation during dual scheduling", cancels)
	logMatchLoadLatency(t, "scheduler start to matched observed through SSE", notices)
}

func TestPostgresMatchHotQueueModeIsolation(t *testing.T) {
	store, otherStore := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	key := rand.Text() + rand.Text()
	hot := useMatchPolicy("hot-"+rand.Text(), MatchPolicy{})
	rare := useMatchPolicy("rare-"+rand.Text(), MatchPolicy{})
	rare.NumericProperties = []string{"rating"}
	hotWork, release := make(chan struct{}), make(chan struct{})
	var signal, unblock sync.Once
	resume := func() { unblock.Do(func() { close(release) }) }
	defer resume()
	wrap := func(worker *API) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/internal/v1/rooms" {
				signal.Do(func() { close(hotWork) })
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			worker.ServeHTTP(w, r)
		})
	}
	hotRoom, _, _ := lateRoomTestHost(t, ctx, store, key, hot, "east", wrap)
	rareRoom, _ := placementTestHost(t, ctx, store, key, HostClusterOptions{}, 8, 24, rare)
	first, firstHTTP := matchLoadHost(t, ctx, store, key, hot)
	second, secondHTTP := matchLoadHost(t, ctx, otherStore, key, rare)
	hotFirst := submitMatchLoadPlayer(t, ctx, store, firstHTTP, hot.Key, 0, false)
	hotSecond := submitMatchLoadPlayer(t, ctx, store, firstHTTP, hot.Key, 0, false)
	rareFirst := submitMatchLoadPlayer(t, ctx, store, secondHTTP, rare.Key, 5, true)
	withdraw := submitMatchLoadPlayer(t, ctx, store, secondHTTP, rare.Key, 10, true)
	setMatchLoadQueueLimit(t, ctx, store, 2)

	hotDone := make(chan error, 1)
	go func() { hotDone <- first.matcher.Tick(ctx) }()
	select {
	case <-hotWork:
	case err := <-hotDone:
		t.Fatalf("expected hot scheduler to reach the room worker: %v", err)
	case <-ctx.Done():
		t.Fatalf("hot scheduler did not reach the room worker: %v", ctx.Err())
	}
	// The worker is keeping the original hot request open. Submission,
	// cancellation and allocation in another mode must complete meanwhile.
	unrelated, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	started := time.Now()
	roomTestRequest(t, unrelated, secondHTTP, http.MethodDelete, "/v1/matchmaking/tickets/"+withdraw.id,
		withdraw.AccessToken, "", http.StatusNoContent, nil)
	withdrawLatency := time.Since(started)
	// The hot mode still has its two in-flight tickets. Only the rare mode's
	// own limit can prevent it from taking the seat opened by cancellation.
	rareSecond := submitMatchLoadPlayer(t, unrelated, store, secondHTTP, rare.Key, 5, true)
	if err := second.matcher.Tick(unrelated); err != nil {
		t.Fatalf("unrelated mode scheduler under hot allocation: %v", err)
	}
	for _, player := range []matchLoadPlayer{rareFirst, rareSecond} {
		current := matchConfirmationStatus(t, unrelated, secondHTTP, player.Session)
		if current.ID != player.id || current.State != "matched" || current.Grant == nil || current.Grant.Room.Node.ID != rareRoom.node.ID {
			t.Fatalf("rare mode was delayed by the hot worker: %+v", current)
		}
	}
	if current := matchConfirmationStatus(t, unrelated, secondHTTP, withdraw.Session); current.State != "idle" {
		t.Fatalf("rare mode cancellation did not commit: %+v", current)
	}
	select {
	case err := <-hotDone:
		t.Fatalf("unrelated work completed after hot allocation stopped: %v", err)
	default:
	}
	t.Logf("rare mode admission=%s cancellation=%s while hot allocation was parked", rareSecond.submitTime, withdrawLatency)
	resume()
	if err := <-hotDone; err != nil {
		t.Fatalf("resume hot worker: %v", err)
	}
	for _, player := range []matchLoadPlayer{hotFirst, hotSecond} {
		current := matchConfirmationStatus(t, ctx, firstHTTP, player.Session)
		if current.ID != player.id || current.State != "matched" || current.Grant == nil || current.Grant.Room.Node.ID != hotRoom.node.ID {
			t.Fatalf("the released hot allocation did not complete: %+v", current)
		}
	}
}

func TestPostgresMatchHotQueueContinuesOnReplacement(t *testing.T) {
	store, replacementStore := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	key := rand.Text() + rand.Text()
	mode := useMatchPolicy("resume-"+rand.Text(), MatchPolicy{ConfirmationTimeout: 20 * time.Second})
	mode.NumericProperties = []string{"rating"}
	first, firstHTTP := matchLoadHost(t, ctx, store, key, mode)
	replacement, replacementHTTP := matchLoadHost(t, ctx, replacementStore, key, mode)
	setMatchLoadQueueLimit(t, ctx, store, 1200)

	const noise = 1100
	seedMatchLoad(t, ctx, store, mode.Key, noise)
	// Each old ticket accepts almost every newer ticket, but the newer
	// ticket's minimum disallows the older one. This forces real pair
	// exploration across several scheduler budgets without producing a match.
	if _, err := store.db.ExecContext(ctx, `WITH noise AS (
		SELECT id, (payload #>> '{request,numeric_properties,rating}')::integer AS rating
		FROM match_tickets WHERE mode_key = $1
	)
	UPDATE match_tickets t SET
		created_at = t.created_at + noise.rating * INTERVAL '1 millisecond',
		payload = jsonb_set(t.payload, '{request,numeric_filters,rating}', jsonb_build_object('min', noise.rating + 1))
	FROM noise WHERE t.id = noise.id`, mode.Key); err != nil {
		t.Fatal(err)
	}
	left := submitMatchLoadPlayer(t, ctx, store, firstHTTP, mode.Key, noise+1, true)
	right := submitMatchLoadPlayer(t, ctx, store, replacementHTTP, mode.Key, noise+1, true)
	if err := first.matcher.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	position, err := first.matcher.queue().Position(ctx, mode.Key)
	if err != nil || position == nil {
		t.Fatalf("first matcher failed to checkpoint its exhausted work: %+v %v", position, err)
	}
	if current := matchConfirmationStatus(t, ctx, firstHTTP, left.Session); current.State != "queued" {
		t.Fatalf("test did not hit a search cutoff before the tail: %+v", current)
	}
	if err := first.rooms.ReleaseHost(ctx); err != nil {
		t.Fatal(err)
	}
	if reloaded, err := replacement.matcher.queue().Position(ctx, mode.Key); err != nil || reloaded == nil ||
		!reloaded.Created.Equal(position.Created) || reloaded.ID != position.ID {
		t.Fatalf("replacement's pool cannot read predecessor's cursor: %+v vs %+v, %v", reloaded, position, err)
	}
	if err := replacement.matcher.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	advanced, err := replacement.matcher.queue().Position(ctx, mode.Key)
	if err != nil || advanced == nil || !advanced.Created.After(position.Created) {
		t.Fatalf("replacement restarted its scan at the queue head: %+v -> %+v, %v", position, advanced, err)
	}
	started := time.Now()
	for pass := 2; pass <= 64; pass++ {
		if err := replacement.matcher.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		selected := matchConfirmationStatus(t, ctx, replacementHTTP, left.Session)
		if selected.Confirmation == nil {
			continue
		}
		peer := matchConfirmationStatus(t, ctx, replacementHTTP, right.Session)
		if selected.ID != left.id || peer.ID != right.id || peer.Confirmation == nil ||
			selected.Confirmation.ID != peer.Confirmation.ID || selected.Confirmation.Players != 2 {
			t.Fatalf("replacement selected the wrong participants: %+v / %+v", selected, peer)
		}
		t.Logf("replacement reached the tail on pass %d after checkpointing %s, advancing to %s, and running %s without pacing",
			pass, position.ID, advanced.ID, time.Since(started).Round(time.Millisecond))
		return
	}
	t.Fatal("replacement never reached the tail after resuming a bounded search")
}

func TestPostgresMatchHotQueueAtAdmissionLimit(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	mode := useMatchPolicy("queue-limit-"+rand.Text(), MatchPolicy{ConfirmationTimeout: 20 * time.Second})
	mode.NumericProperties = []string{"rating"}
	matcher, host := matchLoadHost(t, ctx, store, rand.Text()+rand.Text(), mode)
	setMatchLoadQueueLimit(t, ctx, store, matchmaking.MaxQueueLimit)
	seedMatchLoad(t, ctx, store, mode.Key, matchmaking.MaxQueueLimit-2)
	left := submitMatchLoadPlayer(t, ctx, store, host, mode.Key, matchmaking.MaxQueueLimit, true)
	right := submitMatchLoadPlayer(t, ctx, store, host, mode.Key, matchmaking.MaxQueueLimit, true)
	overflow, character := roomTestPlayer(t, ctx, store)
	body, err := json.Marshal(matchmaking.Request{Mode: mode.Key, CharacterID: character.ID})
	if err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, host, http.MethodPost, "/v1/matchmaking", overflow.AccessToken, string(body), http.StatusTooManyRequests, nil)
	started := time.Now()
	if err := matcher.matcher.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	first := matchConfirmationStatus(t, ctx, host, left.Session)
	second := matchConfirmationStatus(t, ctx, host, right.Session)
	if first.Confirmation == nil || second.Confirmation == nil || first.Confirmation.ID != second.Confirmation.ID {
		t.Fatalf("the two compatible tickets at the queue limit did not form a match: %+v / %+v", first, second)
	}
	t.Logf("formed a group at the end of %d tickets in %s", matchmaking.MaxQueueLimit, time.Since(started).Round(time.Millisecond))
}

func TestPostgresMatchRetiresExpiredPlacementsFromRemovedModes(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	oldMode := "disabled-" + rand.Text()
	newMode := useMatchPolicy("active-"+rand.Text(), MatchPolicy{})
	matcher, host := matchLoadHost(t, ctx, store, rand.Text()+rand.Text(), newMode)
	player, character := roomTestPlayer(t, ctx, store)
	data := matchmaking.TicketData{FormatVersion: 1, Leader: player.Identity.ID, Request: matchmaking.Request{Mode: oldMode, CharacterID: character.ID},
		Members: []admission.Member{{Account: player.Identity.ID, Character: character.ID}}}
	stale := &matchmaking.Ticket{ID: rand.Text(), State: "allocating", Created: time.Now().Add(-time.Minute), Expires: time.Now().Add(-time.Second), Data: data}
	stale.Batch = stale.ID
	if err := matcher.matcher.queue().Insert(ctx, stale); err != nil {
		t.Fatal(err)
	}
	if err := matcher.matcher.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	current := submitMatchPolicy(t, ctx, host, player, matchmaking.Request{Mode: newMode.Key, CharacterID: character.ID})
	if current.State != "queued" || current.ID == stale.ID {
		t.Fatalf("the disabled mode still held the player's queue slot: %+v", current)
	}
}

func setMatchLoadQueueLimit(t *testing.T, ctx context.Context, store *Store, value int) {
	t.Helper()
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	limit, err := store.setRuntimeSetting(ctx, admin.Identity, rand.Text(), matchQueueLimit, value)
	if err != nil || limit.Value != value || limit.Revision == "" {
		t.Fatalf("queue limit %d was not accepted: %+v, %v", value, limit, err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if _, err := store.db.ExecContext(cleanup, `DELETE FROM config_releases WHERE id = $1::bigint`, limit.Revision); err != nil {
			t.Errorf("remove temporary queue limit: %v", err)
		}
	})
}

type matchLoadPlayer struct {
	Session
	id         string
	submitTime time.Duration
}

func submitMatchLoadPlayer(t *testing.T, ctx context.Context, store *Store, host *httptest.Server, mode string,
	rating float64, filter bool) matchLoadPlayer {
	t.Helper()
	player, character := roomTestPlayer(t, ctx, store)
	request := matchmaking.Request{Mode: mode, CharacterID: character.ID, Region: "east", Labels: map[string]string{"phase": "open"}}
	if filter {
		request.NumericProperties = matchmaking.NumericProperties{"rating": rating}
		request.NumericFilters = map[string]matchmaking.NumericRange{"rating": {Min: &rating, Max: &rating}}
	}
	started := time.Now()
	status := submitMatchPolicy(t, ctx, host, player, request)
	if status.State != "queued" || status.ID == "" {
		t.Fatalf("expected queued player, got %+v", status)
	}
	return matchLoadPlayer{player, status.ID, time.Since(started)}
}

func seedMatchLoad(t *testing.T, ctx context.Context, store *Store, mode string, count int) {
	t.Helper()
	// Use one transaction with real account, character, ticket and membership
	// rows. The load itself never needs sessions or password hashing.
	_, err := InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
		for _, query := range []string{
			`INSERT INTO accounts (id, email, display_name, password_hash)
			SELECT $1 || '-a-' || n, $1 || '-' || n || '@example.test', 'Queue load', '\x'::bytea
			FROM generate_series(1, $2::integer) AS n`,
			`INSERT INTO characters (id, account_id, name, template_key, save_data)
			SELECT $1 || '-c-' || n, $1 || '-a-' || n, 'Queue load', 'fixture', '{}'::jsonb
			FROM generate_series(1, $2::integer) AS n`,
			`INSERT INTO match_tickets(id, mode_key, match_state, payload, created_at, expires_at)
			SELECT $1 || '-t-' || n, $1, 'queued', jsonb_build_object(
			  'format_version', 1, 'leader', $1 || '-a-' || n, 'low_level', 1, 'high_level', 1,
			  'request', jsonb_build_object('mode', $1, 'character_id', $1 || '-c-' || n,
			    'min_players', 2, 'region', 'east', 'labels', jsonb_build_object('phase', 'open'),
			    'numeric_properties', jsonb_build_object('rating', n),
			    'numeric_filters', jsonb_build_object('rating', jsonb_build_object('min', n, 'max', n))),
			  'members', jsonb_build_array(jsonb_build_object('account_id', $1 || '-a-' || n, 'character_id', $1 || '-c-' || n))),
			  statement_timestamp() - INTERVAL '1 minute', statement_timestamp() + INTERVAL '5 minutes'
			FROM generate_series(1, $2::integer) AS n`,
			`INSERT INTO match_ticket_members (account_id, ticket_id, slot)
			SELECT $1 || '-a-' || n, $1 || '-t-' || n, 0 FROM generate_series(1, $2::integer) AS n`,
		} {
			if _, err := tx.ExecContext(ctx, query, mode, count); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		for _, query := range []string{`DELETE FROM match_tickets WHERE mode_key = $1`,
			`DELETE FROM characters WHERE id LIKE $1 || '-c-%'`, `DELETE FROM accounts WHERE id LIKE $1 || '-a-%'`} {
			if _, err := store.db.ExecContext(cleanup, query, mode); err != nil {
				t.Errorf("clear match load fixture: %v", err)
			}
		}
	})
}

func matchLoadHost(t *testing.T, ctx context.Context, store *Store, key string, modes ...Mode) (*API, *httptest.Server) {
	t.Helper()
	server := httptest.NewUnstartedServer(nil)
	t.Cleanup(server.Close)
	rooms, err := NewRooms(nil, roomdirectory.Node{ID: rand.Text(), API: "http://" + server.Listener.Addr().String(), Role: roomdirectory.NodeMatchmaker}, modes)
	if err != nil {
		t.Fatal(err)
	}
	if err := publishTestCluster(ctx, rooms, store, key, HostClusterOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := rooms.ReleaseHost(cleanup); err != nil {
			t.Errorf("release match load host: %v", err)
		}
	})
	api, err := NewAPI(store, rooms, APIOptions{Templates: []CharacterTemplate{{Key: "fixture", Name: "Fixture", Initial: json.RawMessage(`{}`)}}})
	if err != nil {
		t.Fatal(err)
	}
	server.Config.Handler = api
	server.Start()
	return api, server
}

type matchLoadObservation struct {
	index  int
	status matchmaking.Status
	delay  time.Duration
	err    error
}

func openMatchLoadStream(t *testing.T, ctx context.Context, host *httptest.Server, player Session) *bufio.Scanner {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, host.URL+"/v1/live", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+player.AccessToken)
	response, err := host.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })
	if response.StatusCode != http.StatusOK {
		t.Fatalf("subscription returned %d", response.StatusCode)
	}
	scanner := bufio.NewScanner(response.Body)
	if err := awaitMatchLoadEvent(scanner, "ready"); err != nil {
		t.Fatal(err)
	}
	return scanner
}

func awaitMatchLoadEvent(scanner *bufio.Scanner, event string) error {
	for scanner.Scan() {
		if scanner.Text() == "event: "+event {
			return nil
		}
	}
	return fmt.Errorf("SSE stream ended waiting for %s: %v", event, scanner.Err())
}

func readMatchLoadStatus(ctx context.Context, host *httptest.Server, player Session) (matchmaking.Status, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, host.URL+"/v1/matchmaking/current", nil)
	if err != nil {
		return matchmaking.Status{}, err
	}
	request.Header.Set("Authorization", "Bearer "+player.AccessToken)
	response, err := host.Client().Do(request)
	if err != nil {
		return matchmaking.Status{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return matchmaking.Status{}, fmt.Errorf("match status returned %d", response.StatusCode)
	}
	var status matchmaking.Status
	err = json.NewDecoder(response.Body).Decode(&status)
	return status, err
}

func logMatchLoadLatency(t *testing.T, name string, samples []time.Duration) {
	t.Helper()
	slices.Sort(samples)
	nearestRank := func(p int) time.Duration { return samples[(p*len(samples)+99)/100-1].Round(time.Millisecond) }
	t.Logf("%s n=%d p50=%s p95=%s p99=%s", name, len(samples), nearestRank(50), nearestRank(95), nearestRank(99))
}
