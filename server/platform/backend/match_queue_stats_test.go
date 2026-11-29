package backend

import (
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func TestMatchQueueLatencyWindowAndMetrics(t *testing.T) {
	isBound := func(value *float64, want float64) bool { return value != nil && *value == want }
	var stats matchQueueStats
	stats.observe("arena", 100, []float64{0.001, 0.01, 0.16, 2}, false)
	stats.observe("arena", 129, []float64{0.64}, false)
	stats.observe("arena", 129, []float64{0.002}, true)
	stats.observe("other", 129, []float64{10}, false)
	queues := []matchQueueView{{QueueOccupancy: matchmaking.QueueOccupancy{Mode: "arena", QueuedGroups: 4, InFlightGroups: 2}}}
	stats.snapshot(queues, 129)
	arena := queues[0]
	if wait := arena.MatchWait; wait.Samples != 5 || !isBound(wait.P50Seconds, 0.16) || !isBound(wait.P95Seconds, 2) || !isBound(wait.P99Seconds, 2) {
		t.Fatalf("unexpected recent wait quantiles: %+v", wait)
	}
	if cancel := arena.CancelLatency; cancel.Samples != 1 || !isBound(cancel.P99Seconds, 0.002) {
		t.Fatalf("unexpected cancellation samples: %+v", cancel)
	}
	stats.observe("arena", 130, []float64{0.02}, false)
	stats.snapshot(queues, 130)
	if wait := queues[0].MatchWait; wait.Samples != 2 || !isBound(wait.P50Seconds, 0.02) || !isBound(wait.P99Seconds, 0.64) {
		t.Fatalf("overwritten interval still appears in the recent window: %+v", wait)
	}
	stats.snapshot(queues, 160)
	if wait := queues[0].MatchWait; wait.Samples != 0 || wait.P95Seconds != nil || queues[0].CancelLatency.Samples != 0 {
		t.Fatalf("expired intervals still appear in the recent window: %+v", queues)
	}
	var metrics strings.Builder
	writeMatchQueueMetrics(&metrics, queues)
	for _, expected := range []string{
		`astra_matchmaking_queued_groups{mode="arena"} 4`,
		`astra_matchmaking_in_flight_groups{mode="arena"} 2`,
		`astra_matchmaking_wait_seconds_bucket{mode="arena",le="0.02"} 3`,
		`astra_matchmaking_wait_seconds_bucket{mode="arena",le="+Inf"} 6`,
		`astra_matchmaking_wait_seconds_count{mode="arena"} 6`,
		`astra_matchmaking_cancel_latency_seconds_count{mode="arena"} 1`,
	} {
		if !strings.Contains(metrics.String(), expected+"\n") {
			t.Fatalf("scrape lost its cumulative sample: %q", expected)
		}
	}
}
