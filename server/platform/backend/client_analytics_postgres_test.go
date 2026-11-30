package backend

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/analytics"
)

func TestPostgresClientAnalyticsBatches(t *testing.T) {
	first, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	entry, other := operatorTestHost(t, first, nil), operatorTestHost(t, peer, nil)
	player := roomTestSession(t, ctx, first, Player, "game")
	another := roomTestSession(t, ctx, peer, Player, "game")
	admin := roomTestSession(t, ctx, first, Admin, "operator")
	analyst := roomTestSession(t, ctx, peer, Operator, "operator")
	key := "client-analytics-" + strings.ToLower(rand.Text())
	if _, err := first.saveOperatorTemplate(ctx, admin.Identity, staff.Template{Key: key, Name: "Analytics only",
		Permissions: []string{operatorAnalyticsPermission}}, true); err != nil {
		t.Fatal(err)
	}
	if err := first.assignOperatorTemplate(ctx, admin.Identity, analyst.ID, "", key); err != nil {
		t.Fatal(err)
	}

	// A delayed upload may describe a room that has already closed.
	room, kind := rand.Text(), "movement."+rand.Text()
	newer := analytics.ClientEvent{ID: rand.Text(), Kind: kind, Room: room, Mode: "skyway",
		OccurredAt: time.Now().UTC().Add(-40 * 24 * time.Hour).Truncate(time.Microsecond),
		Properties: json.RawMessage(`{"speed":9007199254740993,"axis":"y"}`)}
	older := newer
	older.ID, older.OccurredAt = rand.Text(), newer.OccurredAt.Add(-72*time.Hour)
	equivalent := older
	equivalent.OccurredAt = older.OccurredAt.In(time.FixedZone("UTC+08", 8*60*60))
	equivalent.Properties = json.RawMessage(`{"axis":"y","speed":9007199254740993.0}`)
	post := "/v1/analytics/events"
	send := func(token, body string, status int) {
		t.Helper()
		roomTestRequest(t, ctx, entry, http.MethodPost, post, token, body, status, nil)
	}
	valid := analyticsBatchJSON(t, newer)
	send("", valid, http.StatusUnauthorized)
	send(admin.AccessToken, valid, http.StatusForbidden)
	for _, field := range []string{"source", "account_id", "recorded_at"} {
		send(player.AccessToken, strings.Replace(valid, `"id":`, `"`+field+`":"spoof","id":`, 1), http.StatusBadRequest)
	}
	send(player.AccessToken, `{"events":[]}`, http.StatusBadRequest)
	send(player.AccessToken, analyticsBatchJSON(t, make([]analytics.ClientEvent, analytics.MaxClientEvents+1)...), http.StatusBadRequest)
	send(player.AccessToken, strings.Repeat(" ", clientAnalyticsBodyBytes)+valid, http.StatusBadRequest)
	reserved := newer
	reserved.Kind = roomCreatedAnalytics
	send(player.AccessToken, analyticsBatchJSON(t, reserved), http.StatusBadRequest)

	send(player.AccessToken, valid, http.StatusNoContent)
	batch := analyticsBatchJSON(t, older, equivalent)
	start := make(chan struct{})
	var waiting sync.WaitGroup
	waiting.Go(func() {
		<-start
		send(player.AccessToken, batch, http.StatusNoContent)
	})
	waiting.Go(func() {
		<-start
		roomTestRequest(t, ctx, other, http.MethodPost, post, player.AccessToken, batch, http.StatusNoContent, nil)
	})
	close(start)
	waiting.Wait()
	send(another.AccessToken, valid, http.StatusNoContent)

	conflict := older
	conflict.Kind = "different." + rand.Text()
	fresh := newer
	fresh.ID = rand.Text()
	send(player.AccessToken, analyticsBatchJSON(t, fresh, conflict), http.StatusConflict)
	send(player.AccessToken, analyticsBatchJSON(t, fresh, older, conflict), http.StatusConflict)
	var names int
	if err := first.DB().QueryRowContext(ctx, `SELECT count(*) FROM analytics_events WHERE room_id = $1`, room).Scan(&names); err != nil || names != 3 {
		t.Fatalf("retries did not deduplicate or a conflicting batch wrote rows: %d %v", names, err)
	}

	base := "/v1/admin/analytics?source=client&kind=" + kind + "&room=" + room
	account := "&account_id=" + player.ID
	roomTestRequest(t, ctx, entry, http.MethodGet, base+account, analyst.AccessToken, "", http.StatusForbidden, nil)
	var masked AnalyticsPage
	roomTestRequest(t, ctx, entry, http.MethodGet, base, analyst.AccessToken, "", http.StatusOK, &masked)
	if len(masked.Events) != 3 {
		t.Fatalf("unexpected masked list: %+v", masked)
	}
	for _, event := range masked.Events {
		if event.Source != analytics.SourceClient || event.Account != "" || event.OccurredAt == nil || event.Key == newer.ID ||
			event.RecordedAt.Before(newer.OccurredAt) || !strings.Contains(string(event.Properties), "9007199254740993") {
			t.Fatalf("invalid client observation: %+v", event)
		}
	}
	var received, ordered, continuation AnalyticsPage
	roomTestRequest(t, ctx, entry, http.MethodGet, base+account, admin.AccessToken, "", http.StatusOK, &received)
	if len(received.Events) != 2 || !received.Events[0].OccurredAt.Equal(older.OccurredAt) {
		t.Fatalf("arrival order did not preserve delayed upload: %+v", received)
	}
	timeline := base + account + "&order=occurred&limit=1"
	roomTestRequest(t, ctx, other, http.MethodGet, timeline, admin.AccessToken, "", http.StatusOK, &ordered)
	if len(ordered.Events) != 1 || ordered.NextCursor == "" || ordered.Events[0].Account != player.ID ||
		!ordered.Events[0].OccurredAt.Equal(newer.OccurredAt) {
		t.Fatalf("wrong first occurrence page: %+v", ordered)
	}
	after := "&after=" + url.QueryEscape(ordered.NextCursor)
	roomTestRequest(t, ctx, entry, http.MethodGet, timeline+after, admin.AccessToken, "", http.StatusOK, &continuation)
	if len(continuation.Events) != 1 || continuation.NextCursor != "" || !continuation.Events[0].OccurredAt.Equal(older.OccurredAt) {
		t.Fatalf("wrong continuation: %+v", continuation)
	}
	roomTestRequest(t, ctx, other, http.MethodGet, base+account+after, admin.AccessToken, "", http.StatusBadRequest, nil)

	// A typical full batch is larger than the JSON limit for regular game requests.
	bulk := make([]analytics.ClientEvent, analytics.MaxClientEvents)
	bulkKind := "fixture.bulk." + rand.Text()
	properties := json.RawMessage(`{"sample":"` + strings.Repeat("x", 1500) + `"}`)
	for i := range bulk {
		bulk[i] = analytics.ClientEvent{ID: rand.Text(), Kind: bulkKind, OccurredAt: newer.OccurredAt, Properties: properties}
	}
	send(player.AccessToken, analyticsBatchJSON(t, bulk...), http.StatusNoContent)
	if err := first.DB().QueryRowContext(ctx, `SELECT count(*) FROM analytics_events WHERE kind = $1`, bulkKind).Scan(&names); err != nil ||
		names != analytics.MaxClientEvents {
		t.Fatalf("full batch: %d records, %v", names, err)
	}
}

func TestPostgresClientAnalyticsSlowBodiesDoNotOccupyWriters(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	entry := operatorTestHost(t, store, nil)
	player := roomTestSession(t, ctx, store, Player, "game")
	const path = "/v1/analytics/events"

	replies := make([]*bufio.Reader, 0, clientAnalyticsWriters)
	for range clientAnalyticsWriters {
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", entry.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().Add(2 * clientAnalyticsReadTimeout)); err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Length: 256\r\nExpect: 100-continue\r\n\r\n",
			path, entry.Listener.Addr(), player.AccessToken); err != nil {
			t.Fatal(err)
		}
		reader := bufio.NewReader(conn)
		response, err := http.ReadResponse(reader, nil)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusContinue {
			t.Fatalf("body reader did not start: %s", response.Status)
		}
		if _, err := fmt.Fprint(conn, `{"events":[`); err != nil {
			t.Fatal(err)
		}
		replies = append(replies, reader)
	}
	event := analytics.ClientEvent{ID: rand.Text(), Kind: "scene.stall", OccurredAt: time.Now().UTC()}
	roomTestRequest(t, ctx, entry, http.MethodPost, path, player.AccessToken, analyticsBatchJSON(t, event), http.StatusNoContent, nil)
	for _, reader := range replies {
		response, err := http.ReadResponse(reader, nil)
		if err != nil {
			t.Fatalf("body deadline did not produce a response: %v", err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusRequestTimeout {
			t.Fatalf("slow body returned %s", response.Status)
		}
	}
}

func TestPostgresClientAnalyticsBackpressure(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	entry := operatorTestHost(t, store, nil)
	player := roomTestSession(t, ctx, store, Player, "game")
	blocked, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocked.Rollback()
	if _, err := blocked.ExecContext(ctx, `LOCK TABLE analytics_events IN SHARE MODE`); err != nil {
		t.Fatal(err)
	}

	event := analytics.ClientEvent{ID: rand.Text(), Kind: "scene.stall", OccurredAt: time.Now().UTC()}
	post := "/v1/analytics/events"
	body := analyticsBatchJSON(t, event)
	var inflight sync.WaitGroup
	for range clientAnalyticsWriters {
		inflight.Go(func() {
			roomTestRequest(t, ctx, entry, http.MethodPost, post, player.AccessToken, body, http.StatusServiceUnavailable, nil)
		})
	}
	defer inflight.Wait()
	deadline := time.Now().Add(1500 * time.Millisecond)
	for {
		var waiting int
		if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%INSERT INTO analytics_events AS stored%'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == clientAnalyticsWriters {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected %d blocked analytics uploads, have %d", clientAnalyticsWriters, waiting)
		}
		time.Sleep(10 * time.Millisecond)
	}
	var response struct{ Code string }
	roomTestRequest(t, ctx, entry, http.MethodPost, post, player.AccessToken, body, http.StatusTooManyRequests, &response)
	if response.Code != "analytics_busy" {
		t.Fatalf("wrong overload response: %+v", response)
	}
	roomTestRequest(t, ctx, entry, http.MethodGet, "/v1/accounts/me", player.AccessToken, "", http.StatusOK, nil)
	inflight.Wait()
	if err := blocked.Rollback(); err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, entry, http.MethodPost, post, player.AccessToken, body, http.StatusNoContent, nil)
}

func analyticsBatchJSON(t *testing.T, events ...analytics.ClientEvent) string {
	t.Helper()
	data, err := json.Marshal(struct {
		Events []analytics.ClientEvent `json:"events"`
	}{events})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
