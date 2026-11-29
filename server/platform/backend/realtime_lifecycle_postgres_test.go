package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func waitRealtimeLifecycle(t *testing.T, ctx context.Context, observations <-chan PlatformEvent) PlatformEvent {
	t.Helper()
	select {
	case event := <-observations:
		if event.Realtime == nil || event.Source != EventFromRuntime || event.ReceivedAt.IsZero() ||
			event.Name != "realtime.session_"+string(event.Realtime.Stage) {
			t.Fatalf("invalid lifecycle dispatch: %+v", event)
		}
		return event
	case <-ctx.Done():
		t.Fatalf("lifecycle observation timed out: %v", ctx.Err())
		return PlatformEvent{}
	}
}

func realtimeLifecycleHost(t *testing.T, ctx context.Context, store *Store, events *PlatformEvents) (*API, *httptest.Server, context.CancelFunc) {
	t.Helper()
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true
	network, err := netcode.NewServer(idleTransport{}, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = network.Close() })
	rooms, err := NewRooms(network, roomdirectory.Node{ID: rand.Text(), API: "http://127.0.0.1:8080", UDP: "127.0.0.1:7000"},
		[]Mode{useMatchPolicy("fixture", MatchPolicy{})})
	if err != nil {
		t.Fatal(err)
	}
	api, err := NewAPI(store, rooms, APIOptions{Events: events,
		Templates: []CharacterTemplate{{Key: "fixture", Name: "Fixture", Initial: json.RawMessage(`{}`)}}})
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(api)
	live, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		api.RunLive(live)
	}()
	t.Cleanup(func() { stop(); <-done; host.Close() })
	return api, host, stop
}

func TestPostgresRealtimeLifecycleObservesAuthorizedSSEAcrossHosts(t *testing.T) {
	entryStore, workerStore := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 22*time.Second)
	defer cancel()
	observations := make(chan PlatformEvent, 32)
	events, err := NewPlatformEvents(ctx, PlatformEventOptions{Handlers: []PlatformEventHandler{
		func(_ context.Context, event PlatformEvent) error { observations <- event; return nil },
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); events.Wait() }()
	entryAPI, entry, _ := realtimeLifecycleHost(t, ctx, entryStore, events)
	workerAPI, worker, stopWorker := realtimeLifecycleHost(t, ctx, workerStore, events)
	user := roomTestSession(t, ctx, entryStore, Player, "game")
	open := func(host *httptest.Server, path string) *http.Response {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, host.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+user.AccessToken)
		response, err := host.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = response.Body.Close() })
		if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "text/event-stream" {
			t.Fatalf("open %s: %s", path, response.Status)
		}
		return response
	}
	observe := func(transport RealtimeTransport, stage RealtimeStage, node string, reason RealtimeEndReason) RealtimeSessionEvent {
		t.Helper()
		event := waitRealtimeLifecycle(t, ctx, observations)
		actual := *event.Realtime
		if event.AccountID != user.ID || event.SessionID != user.SessionID || actual.Transport != transport ||
			actual.Stage != stage || actual.Node != node || actual.EndReason != reason || actual.ID == "" {
			t.Fatalf("unexpected authenticated session: %+v %+v", event, actual)
		}
		return actual
	}
	expectPair := func(start, end RealtimeSessionEvent) {
		t.Helper()
		if start.ID != end.ID || start.Sequence != 1 || end.Sequence != 2 {
			t.Fatalf("transport did not pair its lifecycle: %+v %+v", start, end)
		}
	}
	roomTestRequest(t, ctx, entry, http.MethodGet, "/v1/live", "", "", http.StatusUnauthorized, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, "/v1/live?online_notifications=invalid",
		user.AccessToken, "", http.StatusBadRequest, nil)
	peer := roomTestSession(t, ctx, workerStore, Player, "game")
	chatPath := chatPresenceFixturePath("direct", peer.ID)
	roomTestRequest(t, ctx, entry, http.MethodGet, chatPath, user.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/social/friends/"+peer.ID+"/request", user.AccessToken, "", http.StatusNoContent, nil)
	roomTestRequest(t, ctx, worker, http.MethodPost, "/v1/social/friends/"+user.ID+"/accept", peer.AccessToken, "", http.StatusNoContent, nil)
	for _, fixture := range []struct {
		path string
		kind RealtimeTransport
	}{
		{"/v1/live?online_notifications=true", RealtimeLobbySSE},
		{"/v1/rooms/live", RealtimeDirectorySSE},
		{"/v1/parties/live", RealtimePartySSE},
		{"/v1/presence/live", RealtimePresenceSSE},
		{"/v1/live/configs?key=fixture&key=second", RealtimeConfigSSE},
		{chatPath, RealtimeChatSSE},
	} {
		feed := open(entry, fixture.path)
		started := observe(fixture.kind, RealtimeStarted, entryAPI.rooms.node.ID, "")
		if err := feed.Body.Close(); err != nil {
			t.Fatal(err)
		}
		ended := observe(fixture.kind, RealtimeEnded, entryAPI.rooms.node.ID, RealtimeDisconnected)
		expectPair(started, ended)
	}
	stream, err := entryStore.OpenRealtimeStream(ctx, "lifecycle", rand.Text(), RealtimeStreamOptions{
		Accounts: []string{user.ID}, Lifetime: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/streams/" + stream.ID + "/live"
	original, initial := openRealtimeTestFeed(t, ctx, entry, path, user)
	first := observe(RealtimeStreamSSE, RealtimeStarted, entryAPI.rooms.node.ID, "")
	if first.PresenceID != initial.Self.ID || first.Stream != stream.ID || first.Resumed {
		t.Fatalf("initial stream identity: %+v", first)
	}
	if err := original.body.Close(); err != nil {
		t.Fatal(err)
	}
	expectPair(first, observe(RealtimeStreamSSE, RealtimeEnded, entryAPI.rooms.node.ID, RealtimeDisconnected))
	reconnect := fmt.Sprintf("%s?presence=%s&after=%d", path, initial.Self.ID, initial.Cursor)
	resumed, _ := openRealtimeTestFeed(t, ctx, worker, reconnect, user)
	second := observe(RealtimeStreamSSE, RealtimeStarted, workerAPI.rooms.node.ID, "")
	if !second.Resumed || second.PresenceID != first.PresenceID || second.ID == first.ID {
		t.Fatalf("cross-host resume did not retain logical presence and replace the connection: %+v", second)
	}
	roomTestRequest(t, ctx, entry, http.MethodDelete, "/v1/sessions/current", user.AccessToken, "", http.StatusNoContent, nil)
	if err := markLive(ctx, entryStore.db, streamTopic(stream.ID)); err != nil {
		t.Fatal(err)
	}
	assertChatPresenceFixtureRevoked(t, resumed.reader)
	expectPair(second, observe(RealtimeStreamSSE, RealtimeEnded, workerAPI.rooms.node.ID, RealtimeAuthorizationLost))
	user = roomTestSession(t, ctx, workerStore, Player, "game")
	open(worker, "/v1/live")
	start := observe(RealtimeLobbySSE, RealtimeStarted, workerAPI.rooms.node.ID, "")
	stopWorker()
	expectPair(start, observe(RealtimeLobbySSE, RealtimeEnded, workerAPI.rooms.node.ID, RealtimeHostShutdown))
	select {
	case extra := <-observations:
		t.Fatalf("unauthorized or multiplexed subscription emitted an extra event: %+v", extra.Realtime)
	default:
	}
}
