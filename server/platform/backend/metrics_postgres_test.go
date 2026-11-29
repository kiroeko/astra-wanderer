package backend

import (
	"bufio"
	"context"
	"crypto/rand"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPostgresMetricsScrapeSurvivesUnavailableDatabasePool(t *testing.T) {
	store := testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	seed := operatorTestHost(t, store, nil)
	key := rand.Text() + rand.Text()
	api, err := NewAPI(store, seed.Config.Handler.(*API).rooms, APIOptions{
		Templates: []CharacterTemplate{{Key: "fixture", Name: "Fixture", Initial: []byte(`{}`)}}, MetricsScrapeToken: key,
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(api)
	server.Config.ConnState = api.ObserveHTTPConnection
	server.Start()
	defer server.Close()
	game := roomTestSession(t, ctx, store, Player, "game")
	operator := roomTestSession(t, ctx, store, Admin, "operator")
	roomTestRequest(t, ctx, server, http.MethodGet, "/metrics", "", "", http.StatusUnauthorized, nil)
	roomTestRequest(t, ctx, server, http.MethodGet, "/metrics", game.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, server, http.MethodGet, "/v1/admin/dashboard", key, "", http.StatusUnauthorized, nil)
	roomTestRequest(t, ctx, server, http.MethodGet, "/metrics?node=other", key, "", http.StatusForbidden, nil)

	feedRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/v1/live", nil)
	if err != nil {
		t.Fatal(err)
	}
	feedRequest.Header.Set("Authorization", "Bearer "+game.AccessToken)
	feed, err := server.Client().Do(feedRequest)
	if err != nil {
		t.Fatal(err)
	}
	defer feed.Body.Close()
	if feed.StatusCode != http.StatusOK || feed.Header.Get("Content-Type") != "text/event-stream" ||
		feed.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatal("HTTP metering changed SSE headers")
	}
	readPresenceEvent(t, bufio.NewReader(feed.Body), "ready", &struct{}{})
	operatorMetrics := metricsFixtureGet(t, ctx, server, "/metrics", operator.AccessToken, http.StatusOK)
	assertMetricText(t, operatorMetrics, "astra_metrics_database_up 1\n", "astra_http_requests_in_flight 2\n",
		"astra_http_connections{state=\"active\"} 2\n", "astra_postgres_pool_connections{state=\"limit\"} 24\n",
		"astra_accounts ", "astra_process_id ", "astra_room_tick_duration_seconds_count ")
	config := metricsFixtureGet(t, ctx, server, "/v1/admin/host/config", operator.AccessToken, http.StatusOK)
	if !strings.Contains(config, `"metrics_scrape_token_configured":true`) || strings.Contains(config, key) {
		t.Fatal("operator host config did not redact the scrape credential")
	}
	staticMetrics := metricsFixtureGet(t, ctx, server, "/metrics", key, http.StatusOK)
	assertMetricText(t, staticMetrics, "astra_metrics_database_up 1\n", "astra_rooms 0\n")

	store.db.SetMaxOpenConns(1)
	poolSeat, err := store.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer poolSeat.Close()
	scrapeStart := time.Now()
	stalled := metricsFixtureGet(t, ctx, server, "/metrics", key, http.StatusOK)
	if elapsed := time.Since(scrapeStart); elapsed > 3*time.Second {
		t.Fatalf("scrape ran out of its database budget: %s", elapsed)
	}
	assertMetricText(t, stalled, "astra_metrics_database_up 0\n", "astra_postgres_pool_connections{state=\"in_use\"} 1\n",
		"astra_postgres_pool_waits_total 1\n", "astra_http_requests_in_flight 2\n", "astra_process_id ",
		"astra_send_payload_bytes_total{class=\"control\"} 0\n", "astra_send_payload_bytes_total{class=\"state\"} 0\n",
		"astra_send_welcome_ack_total{result=\"accepted\"} 0\n")
	if err := poolSeat.Close(); err != nil {
		t.Fatal(err)
	}
	assertMetricText(t, metricsFixtureGet(t, ctx, server, "/metrics", key, http.StatusOK), "astra_metrics_database_up 1\n")
	if err := store.db.Close(); err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, server, http.MethodGet, "/readyz", "", "", http.StatusServiceUnavailable, nil)
	failed := metricsFixtureGet(t, ctx, server, "/metrics", key, http.StatusOK)
	assertMetricText(t, failed, "astra_metrics_database_up 0\n", "astra_postgres_pool_connections{state=\"open\"} 0\n",
		"astra_rooms 0\n", "astra_process_id ", "astra_http_requests_total{method=\"GET\",route=\"/readyz\",status=\"503\"} 1\n",
		"astra_room_tick_duration_seconds_count ", "astra_live_redis_connected ")
	for _, aggregate := range []string{"astra_accounts ", "astra_online ", "astra_pending_rewards ", "astra_matchmaking_groups ", "astra_matchmaking_queued_groups{"} {
		if strings.Contains(failed, aggregate) {
			t.Fatalf("failed database field %q was published as a number", aggregate)
		}
	}
}

func TestPostgresMetricsForwardsOperatorScrapeToSelectedHost(t *testing.T) {
	store := testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()
	_, rooms, entry, worker := roomTestHostsWithWorker(t, ctx, store)
	operator := roomTestSession(t, ctx, store, Admin, "operator")
	roomTestRequest(t, ctx, worker, http.MethodGet, "/healthz", "", "", http.StatusOK, nil)
	const workerOnly = "astra_http_requests_total{method=\"GET\",route=\"/healthz\",status=\"200\"} 1\n"
	actual := metricsFixtureGet(t, ctx, entry, "/metrics?node="+rooms.node.ID, operator.AccessToken, http.StatusOK)
	assertMetricText(t, actual, workerOnly, "astra_metrics_database_up 1\n")
	if !strings.HasPrefix(actual, "astra_accounts ") {
		t.Fatal("healthy scrape did not preserve the first summary line")
	}
	entryOnly := metricsFixtureGet(t, ctx, entry, "/metrics", operator.AccessToken, http.StatusOK)
	if strings.Contains(entryOnly, workerOnly) {
		t.Fatal("forwarded scrape reported the wrong HTTP host")
	}
}

func metricsFixtureGet(t *testing.T, ctx context.Context, server *httptest.Server, path, token string, want int) string {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != want {
		t.Fatalf("%s ended with status %d: %s %v", path, response.StatusCode, body, err)
	}
	return string(body)
}

func assertMetricText(t *testing.T, body string, expected ...string) {
	t.Helper()
	for _, line := range expected {
		if !strings.Contains(body, line) {
			t.Fatalf("missing %q in scrape\n%s", line, body)
		}
	}
}
