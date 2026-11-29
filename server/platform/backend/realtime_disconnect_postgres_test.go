package backend

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/livebus"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func TestPostgresRealtimeDisconnectAcrossHosts(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 9*time.Second)
	defer stop()
	cluster := rand.Text() + rand.Text()
	mode := useMatchPolicy("disconnect-"+rand.Text(), MatchPolicy{})
	events := make(chan PlatformEvent, 20)
	handler, err := NewPlatformEvents(ctx, PlatformEventOptions{Handlers: []PlatformEventHandler{
		func(_ context.Context, event PlatformEvent) error { events <- event; return nil },
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { stop(); handler.Wait() }()
	entry, entryHTTP := disconnectTestHost(t, ctx, first, cluster, mode, nil, "", APIOptions{Events: handler}, nil)
	var reject atomic.Bool
	worker, workerHTTP := disconnectTestHost(t, ctx, second, cluster, mode, nil, "", APIOptions{Events: handler}, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == realtimeDisconnectPath && reject.Load() {
			http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			return true
		}
		return false
	})
	target, sibling := presenceTestSessions(t, ctx, first)
	owner := realtimeSessionTarget{target.ID, target.SessionID}
	entryFeed := openDisconnectFeed(t, ctx, entryHTTP, target)
	workerFeed, _ := openChatDelivery(t, ctx, workerHTTP, target, "/v1/chat/world/global", chatTemporary)
	siblingFeed := openDisconnectFeed(t, ctx, workerHTTP, sibling)
	analyticsEventually(t, ctx, func() bool {
		return len(entry.realtimeHTTP.capture(owner)) == 1 && len(worker.realtimeHTTP.capture(owner)) == 1
	})

	request := func(reason RealtimeDisconnectReason) (RealtimeDisconnectResult, error) {
		return entry.DisconnectRealtimeSession(ctx, target.ID, target.SessionID, reason)
	}
	roomTestRequest(t, ctx, workerHTTP, http.MethodPost, realtimeDisconnectPath, target.AccessToken, "{}", http.StatusForbidden, nil)
	if _, err := entry.DisconnectRealtimeSession(ctx, target.ID, rand.Text(), DisconnectSessionRequested); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unrecognized authentication session: %v", err)
	}
	if _, err := request("forced\nheader"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("free-form disconnect reason was accepted: %v", err)
	}
	reject.Store(true)
	if _, err := request(DisconnectSessionRequested); !errors.Is(err, roomdirectory.ErrUnavailable) {
		t.Fatalf("an unavailable owner did not prevent issuance: %v", err)
	}
	reject.Store(false)
	if pending, err := first.readRealtimeDisconnects(ctx, entry.rooms.node.ID, entry.rooms.directory.incarnation); err != nil || len(pending) != 0 {
		t.Fatalf("failed capture issued a partial command: %+v %v", pending, err)
	}

	got, err := request(DisconnectSessionMaintenance)
	if err != nil || got != (RealtimeDisconnectResult{SSE: 2}) {
		t.Fatalf("disconnect captured %+v: %v", got, err)
	}
	// A second physical connection of the same login starts after issuance,
	// before the owner has processed the PostgreSQL command.
	reopened := openDisconnectFeed(t, ctx, workerHTTP, target)
	analyticsEventually(t, ctx, func() bool { return len(worker.realtimeHTTP.capture(owner)) == 2 })
	go entry.RunLive(ctx)
	go worker.RunLive(ctx)
	awaitIntentionalDisconnect(t, entryFeed.reader, DisconnectSessionMaintenance)
	awaitIntentionalDisconnect(t, workerFeed.reader, DisconnectSessionMaintenance)

	ended := make(map[RealtimeTransport]bool)
	for len(ended) < 2 {
		e := waitRealtimeLifecycle(t, ctx, events)
		if e.Realtime.Stage == RealtimeEnded {
			if e.SessionID != target.SessionID || e.AccountID != target.ID ||
				e.Realtime.EndReason != RealtimeEndReason(DisconnectSessionMaintenance) {
				t.Fatalf("unrelated connection ended or reason changed: %+v", e)
			}
			ended[e.Realtime.Transport] = true
		}
	}
	if !ended[RealtimeChatSSE] || !ended[RealtimeLobbySSE] {
		t.Fatalf("the requested closure was not observed for both transports: %+v", ended)
	}
	for _, login := range []Session{target, sibling} {
		roomTestRequest(t, ctx, entryHTTP, http.MethodGet, "/v1/characters", login.AccessToken, "", http.StatusOK, nil)
	}
	if _, err := second.Inbox.SendBatch(ctx, rand.Text(), rand.Text(), []inbox.Delivery{
		{AccountID: target.ID, Key: "marker", Kind: "disconnect_fixture", Data: json.RawMessage(`{}`)},
	}); err != nil {
		t.Fatal(err)
	}
	awaitDisconnectFixtureEvent(t, reopened.reader, "notifications")
	awaitDisconnectFixtureEvent(t, siblingFeed.reader, "notifications")
}

func TestPostgresRealtimeDisconnectRedisAndFallback(t *testing.T) {
	address := os.Getenv("ASTRA_TEST_REDIS_URL")
	if address == "" {
		t.Skip("run the fixture with --redis to verify targeted wakeups")
	}
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 9*time.Second)
	defer stop()
	topic := "disconnect-fixture:" + rand.Text()
	entryBus, err := livebus.New(address, topic)
	if err != nil {
		t.Fatal(err)
	}
	defer entryBus.Close()
	workerBus, err := livebus.New(address, topic)
	if err != nil {
		t.Fatal(err)
	}
	defer workerBus.Close()
	offline := make(chan struct{})
	probe := streamRedisProbe{workerBus, offline, make(chan string, 32)}
	mode := useMatchPolicy("disconnect-redis-"+rand.Text(), MatchPolicy{})
	key := rand.Text() + rand.Text()
	entry, _ := disconnectTestHost(t, ctx, first, key, mode, nil, "", APIOptions{LiveBus: entryBus}, nil)
	worker, workerHTTP := disconnectTestHost(t, ctx, second, key, mode, nil, "", APIOptions{LiveBus: probe}, nil)
	go entry.RunLive(ctx)
	go worker.RunLive(ctx)
	probeTopic := "disconnect-ready:" + rand.Text()
	for ready := false; !ready; {
		if err := markLive(ctx, first.db, probeTopic); err != nil {
			t.Fatal(err)
		}
		select {
		case seen := <-probe.seen:
			ready = seen == probeTopic
		case <-ctx.Done():
			t.Fatal("Redis did not relay the PostgreSQL wake probe")
		case <-time.After(25 * time.Millisecond):
		}
	}
	player := roomTestSession(t, ctx, worker.store, Player, "game")
	run := func(reason RealtimeDisconnectReason) chatPresenceFixtureStream {
		t.Helper()
		feed := openDisconnectFeed(t, ctx, workerHTTP, player)
		analyticsEventually(t, ctx, func() bool {
			return len(worker.realtimeHTTP.capture(realtimeSessionTarget{player.ID, player.SessionID})) == 1
		})
		if got, err := entry.DisconnectRealtimeSession(ctx, player.ID, player.SessionID, reason); err != nil || got.SSE != 1 {
			t.Fatalf("capture with Redis or fallback: %+v, %v", got, err)
		}
		return feed
	}
	feed := run(DisconnectSessionRequested)
	targetTopic := realtimeDisconnectTopic(worker.rooms.node.ID)
	for received := false; !received; {
		select {
		case observed := <-probe.seen:
			received = observed == targetTopic
		case <-ctx.Done():
			t.Fatal("did not observe targeted disconnect topic via Redis")
		}
	}
	awaitIntentionalDisconnect(t, feed.reader, DisconnectSessionRequested)
	close(offline)
	analyticsEventually(t, ctx, func() bool { return !worker.live.busConnected.Load() })
	feed = run(DisconnectSessionMaintenance)
	awaitIntentionalDisconnect(t, feed.reader, DisconnectSessionMaintenance)
}

func TestPostgresRealtimeDisconnectMatchGrantIsBoundToOriginalLogin(t *testing.T) {
	store := testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 9*time.Second)
	defer stop()
	mode := useMatchPolicy("disconnect-match-"+rand.Text(), MatchPolicy{ConfirmationTimeout: 30 * time.Second})
	first, _, entry, worker := roomTestHostsWithWorker(t, ctx, store, mode)
	go func() { _ = first.network.Run(ctx) }()
	target, sibling := presenceTestSessions(t, ctx, store)
	character, err := store.CreateCharacter(ctx, target.ID, "Bound match fixture", "fixture", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	opponent, opponentCharacter := roomTestPlayer(t, ctx, store)
	request := matchmaking.Request{Mode: mode.Key, CharacterID: character.ID}
	waiting := submitMatchPolicy(t, ctx, entry, target, request)
	offered := submitMatchPolicy(t, ctx, worker, opponent, matchmaking.Request{Mode: mode.Key, CharacterID: opponentCharacter.ID})
	if offered.Confirmation == nil {
		t.Fatal("the match did not enter confirmation")
	}
	group := offered.Confirmation.ID
	confirmMatch(t, ctx, entry, target, waiting.ID, group, true, http.StatusOK)
	confirmMatch(t, ctx, worker, opponent, offered.ID, group, true, http.StatusOK)
	authorized := matchConfirmationStatus(t, ctx, worker, target)
	if authorized.Grant == nil || authorized.Grant.Ticket == "" {
		t.Fatal("the original login did not receive its match grant")
	}

	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, entry, http.MethodGet, "/v1/matchmaking/current", sibling.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, worker, http.MethodPost, "/v1/matchmaking", sibling.AccessToken, string(payload), http.StatusForbidden, nil)
	confirmMatch(t, ctx, entry, sibling, waiting.ID, group, true, http.StatusForbidden)

	for _, status := range []matchmaking.Status{
		submitMatchPolicy(t, ctx, entry, target, request),
		confirmMatch(t, ctx, worker, target, waiting.ID, group, true, http.StatusOK),
	} {
		if status.Grant == nil || status.Grant.Ticket != authorized.Grant.Ticket {
			t.Fatalf("rightful cross-host retry lost the original grant: %+v", status)
		}
	}
}

func disconnectTestHost(t *testing.T, ctx context.Context, store *Store, cluster string, mode Mode, network *netcode.Server,
	udp string, options APIOptions, intercept func(http.ResponseWriter, *http.Request) bool,
) (*API, *httptest.Server) {
	t.Helper()
	httpServer := httptest.NewUnstartedServer(nil)
	t.Cleanup(httpServer.Close)
	node := roomdirectory.Node{ID: rand.Text(), API: "http://" + httpServer.Listener.Addr().String(), UDP: udp, DirectIP: udp != ""}
	if network == nil {
		node.Role = roomdirectory.NodeMatchmaker
	}
	rooms, err := NewRooms(network, node, []Mode{mode})
	if err != nil {
		t.Fatal(err)
	}
	if err := publishTestCluster(ctx, rooms, store, cluster, HostClusterOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = rooms.ReleaseHost(context.Background())
	})
	options.Templates = []CharacterTemplate{{Key: "fixture", Name: "Fixture", Initial: json.RawMessage(`{}`)}}
	api, err := NewAPI(store, rooms, options)
	if err != nil {
		t.Fatal(err)
	}
	prepareTestPersistence(t, api)
	httpServer.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if intercept == nil || !intercept(w, r) {
			api.ServeHTTP(w, r)
		}
	})
	httpServer.Start()
	return api, httpServer
}

func openDisconnectFeed(t *testing.T, ctx context.Context, host *httptest.Server, player Session) chatPresenceFixtureStream {
	t.Helper()
	return openOnlineNotificationFeed(t, ctx, host, player, "")
}

func awaitIntentionalDisconnect(t *testing.T, stream *bufio.Reader, want RealtimeDisconnectReason) {
	t.Helper()
	var data struct{ Reason RealtimeDisconnectReason }
	if err := json.Unmarshal(awaitDisconnectFixtureEvent(t, stream, "disconnected"), &data); err != nil || data.Reason != want {
		t.Fatalf("targeted disconnect reason: %s (%v), wanted %s", data.Reason, err, want)
	}
	assertPresenceStreamClosed(t, stream)
}

func awaitDisconnectFixtureEvent(t *testing.T, stream *bufio.Reader, want string) []byte {
	t.Helper()
	var kind string
	for {
		line, err := stream.ReadString('\n')
		if err != nil {
			t.Fatalf("waiting for realtime event %s: %v", want, err)
		}
		line = strings.TrimSpace(line)
		if event, ok := strings.CutPrefix(line, "event: "); ok {
			kind = event
		}
		if data, ok := strings.CutPrefix(line, "data: "); ok {
			switch {
			case kind == want:
				return []byte(data)
			case kind == "disconnected", kind == "revoked":
				t.Fatalf("got terminal %s with %s while expecting %s", kind, data, want)
			}
		}
	}
}
