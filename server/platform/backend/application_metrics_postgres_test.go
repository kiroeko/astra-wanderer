package backend

import (
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPostgresApplicationMetricsSurviveDatabaseOutage(t *testing.T) {
	store := testPostgresStore(t)
	ctx := t.Context()
	var metrics ApplicationMetrics
	counter, err := metrics.RegisterCounter("actions_committed")
	if err != nil {
		t.Fatal(err)
	}
	gauge, err := metrics.RegisterGauge("pending_assignments")
	if err != nil {
		t.Fatal(err)
	}
	histogram, err := metrics.RegisterDurationHistogram("placement_duration", []time.Duration{500 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	scrape := rand.Text() + rand.Text()
	api, err := NewAPI(store, &Rooms{}, APIOptions{
		Templates:          []CharacterTemplate{{Key: "test", Name: "Test", Initial: []byte("{}")}},
		MetricsScrapeToken: scrape, ApplicationMetrics: &metrics,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := metrics.RegisterGauge("after_start"); err == nil {
		t.Fatal("the live API allowed new metric names")
	}
	server := httptest.NewServer(api)
	defer server.Close()
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	counter.Add(4)
	gauge.Set(3)
	histogram.Observe(250 * time.Millisecond)
	healthy := metricsFixtureGet(t, ctx, server, "/metrics", admin.AccessToken, http.StatusOK)
	assertMetricText(t, healthy, "astra_metrics_database_up 1\n", "astra_app_actions_committed_total 4\n",
		"astra_app_pending_assignments 3\n", "astra_app_placement_duration_seconds_count 1\n")
	if !strings.HasPrefix(healthy, "astra_accounts ") {
		t.Fatal("application metrics changed the standard exposition prefix")
	}

	if err := store.db.Close(); err != nil {
		t.Fatal(err)
	}
	counter.Add(2)
	gauge.Set(1)
	histogram.Observe(time.Second)
	unavailable := metricsFixtureGet(t, ctx, server, "/metrics", scrape, http.StatusOK)
	assertMetricText(t, unavailable, "astra_metrics_database_up 0\n", "astra_app_actions_committed_total 6\n",
		"astra_app_pending_assignments 1\n", "astra_app_placement_duration_seconds_bucket{le=\"0.5\"} 1\n",
		"astra_app_placement_duration_seconds_bucket{le=\"+Inf\"} 2\n", "astra_app_placement_duration_seconds_sum 1.25\n")
}
