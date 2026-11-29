package backend

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"sort"
	"sync"
	"time"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

const (
	matchStatsWindow   = 5 * time.Minute
	matchStatsInterval = 10 * time.Second
	matchStatsSlots    = int64(matchStatsWindow / matchStatsInterval)
	matchStatsCacheTTL = time.Second
)

var matchLatencyBounds = [...]float64{0.001, 0.002, 0.005, 0.01, 0.02, 0.04, 0.08, 0.16, 0.32, 0.64,
	1, 2, 4, 8, 16, 30, 60, 120, 300, 600, 1800, 3600}

type matchLatencyHistogram struct {
	buckets [len(matchLatencyBounds) + 1]uint64
	count   uint64
	sum     float64
}

func (h matchLatencyHistogram) percentile(percent uint64) *float64 {
	if h.count == 0 {
		return nil
	}
	rank := (h.count*percent + 99) / 100
	var cumulative uint64
	for i, bound := range matchLatencyBounds {
		cumulative += h.buckets[i]
		if cumulative >= rank {
			return &bound
		}
	}
	return nil // That percentile is beyond the last finite bucket.
}

type matchLatencyView struct {
	Samples    uint64   `json:"samples"`
	P50Seconds *float64 `json:"p50_seconds"`
	P95Seconds *float64 `json:"p95_seconds"`
	P99Seconds *float64 `json:"p99_seconds"`
}

func (h matchLatencyHistogram) view() matchLatencyView {
	return matchLatencyView{Samples: h.count, P50Seconds: h.percentile(50),
		P95Seconds: h.percentile(95), P99Seconds: h.percentile(99)}
}

type matchLatencyWindow struct {
	interval  int64
	histogram matchLatencyHistogram
}

type matchLatencyHistory struct {
	total  matchLatencyHistogram
	recent [matchStatsSlots]matchLatencyWindow
}

func (h *matchLatencyHistory) observe(interval int64, values []float64) {
	window := &h.recent[interval%matchStatsSlots]
	if window.interval < interval {
		*window = matchLatencyWindow{interval: interval}
	}
	for _, value := range values {
		value = max(0, value)
		bucket := sort.SearchFloat64s(matchLatencyBounds[:], value)
		h.total.buckets[bucket]++
		h.total.count++
		h.total.sum += value
		if window.interval == interval {
			window.histogram.buckets[bucket]++
			window.histogram.count++
		}
	}
}

func (h *matchLatencyHistory) window(interval int64) matchLatencyView {
	var samples matchLatencyHistogram
	for _, bucket := range h.recent {
		if bucket.interval > interval || bucket.interval <= interval-matchStatsSlots {
			continue
		}
		for i, count := range bucket.histogram.buckets {
			samples.buckets[i] += count
		}
		samples.count += bucket.histogram.count
	}
	return samples.view()
}

type matchModeStats struct {
	wait   matchLatencyHistory
	cancel matchLatencyHistory
}

// Latency is recorded where the operation commits. Only configured mode keys
// are passed here. The current queue is read separately from PostgreSQL.
type matchQueueStats struct {
	mu        sync.Mutex
	modes     map[string]*matchModeStats
	occupancy matchQueueOccupancyCache
}

func matchStatsEpoch(at time.Time) int64 { return at.Unix() / int64(matchStatsInterval/time.Second) }

func (s *matchQueueStats) observeWait(mode string, seconds []float64) {
	s.observe(mode, matchStatsEpoch(time.Now()), seconds, false)
}

func (s *matchQueueStats) observeCancel(mode string, duration time.Duration) {
	s.observe(mode, matchStatsEpoch(time.Now()), []float64{duration.Seconds()}, true)
}

func (s *matchQueueStats) observe(mode string, interval int64, seconds []float64, cancellation bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.modes == nil {
		s.modes = make(map[string]*matchModeStats)
	}
	metric := s.modes[mode]
	if metric == nil {
		metric = &matchModeStats{}
		s.modes[mode] = metric
	}
	if cancellation {
		metric.cancel.observe(interval, seconds)
		return
	}
	metric.wait.observe(interval, seconds)
}

type matchQueueOccupancy struct {
	Mode               string   `json:"mode"`
	QueuedGroups       int      `json:"queued_groups"`
	InFlightGroups     int      `json:"in_flight_groups"`
	OldestQueueSeconds *float64 `json:"oldest_queue_seconds"`
}

type matchQueueOccupancyView struct {
	SampledAt time.Time             `json:"sampled_at"`
	Queues    []matchQueueOccupancy `json:"queues"`
}

type matchQueueOccupancyCache struct {
	mu   sync.Mutex
	view matchQueueOccupancyView
}

type matchQueueView struct {
	matchQueueOccupancy
	MatchWait     matchLatencyView `json:"match_wait"`
	CancelLatency matchLatencyView `json:"cancel_latency"`
	waitTotal     matchLatencyHistogram
	cancelTotal   matchLatencyHistogram
}

type matchQueueReport struct {
	Node          roomdirectory.Node `json:"node"`
	WindowSeconds int                `json:"window_seconds"`
	Queues        []matchQueueView   `json:"queues"`
}

func (m *Matchmaker) playerQueueReport(ctx context.Context) (matchQueueOccupancyView, error) {
	cache := &m.queueStats.occupancy
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if time.Since(cache.view.SampledAt) < matchStatsCacheTTL {
		return cache.view, nil
	}
	if err := ctx.Err(); err != nil {
		return matchQueueOccupancyView{}, err
	}
	started := time.Now()
	queues, err := m.readQueueOccupancy(ctx)
	if err != nil {
		return matchQueueOccupancyView{}, err
	}
	cache.view = matchQueueOccupancyView{SampledAt: started, Queues: queues}
	return cache.view, nil
}

func (m *Matchmaker) readQueueOccupancy(ctx context.Context) ([]matchQueueOccupancy, error) {
	queues := make([]matchQueueOccupancy, 0, len(m.rooms.modes))
	for _, key := range slices.Sorted(maps.Keys(m.rooms.modes)) {
		if m.rooms.modes[key].Parent == "" {
			queues = append(queues, matchQueueOccupancy{Mode: key})
		}
	}
	rows, err := m.store.db.QueryContext(ctx, `SELECT mode_key,
		COUNT(*) FILTER (WHERE match_state = 'queued'),
		COUNT(*) FILTER (WHERE match_state <> 'queued'),
		EXTRACT(EPOCH FROM (statement_timestamp() - MIN(created_at) FILTER (WHERE match_state = 'queued')))::double precision
		FROM match_tickets WHERE expires_at > statement_timestamp()
		AND match_state IN ('queued', 'confirming', 'preparing', 'allocating') GROUP BY mode_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var queued, inFlight int
		var oldest sql.NullFloat64
		if err := rows.Scan(&key, &queued, &inFlight, &oldest); err != nil {
			return nil, err
		}
		i, found := slices.BinarySearchFunc(queues, key, func(queue matchQueueOccupancy, key string) int {
			return cmp.Compare(queue.Mode, key)
		})
		if found {
			queues[i].QueuedGroups, queues[i].InFlightGroups = queued, inFlight
			if oldest.Valid {
				age := max(0, oldest.Float64)
				queues[i].OldestQueueSeconds = &age
			}
		}
	}
	return queues, rows.Err()
}

func (m *Matchmaker) queueReport(ctx context.Context) ([]matchQueueView, error) {
	occupancy, err := m.readQueueOccupancy(ctx)
	if err != nil {
		return nil, err
	}
	queues := make([]matchQueueView, len(occupancy))
	for i, item := range occupancy {
		queues[i].matchQueueOccupancy = item
	}
	m.queueStats.snapshot(queues, matchStatsEpoch(time.Now()))
	return queues, nil
}

func (s *matchQueueStats) snapshot(queues []matchQueueView, interval int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range queues {
		queue := &queues[i]
		if metric := s.modes[queue.Mode]; metric != nil {
			queue.MatchWait, queue.CancelLatency = metric.wait.window(interval), metric.cancel.window(interval)
			queue.waitTotal, queue.cancelTotal = metric.wait.total, metric.cancel.total
		}
	}
}

func (a *API) registerMatchQueueRoutes() {
	const path = "/v1/admin/matchmaking/queues"
	a.Protect("GET /v1/matchmaking/queues", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		report, err := runGameREST(a, r, user, "matchmaking.queues", EmptyOperationInput{},
			func(ctx context.Context, _ EmptyOperationInput) (MatchQueueOccupancyView, error) {
				return a.matcher.playerQueueReport(ctx)
			})
		return Respond(w, report, err)
	})
	a.operator("GET "+path, "metrics.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		if forwarded, err := a.routeHost(w, r, r.URL.Query().Get("node")); forwarded || err != nil {
			return err
		}
		queues, err := a.matcher.queueReport(r.Context())
		return Respond(w, matchQueueReport{Node: a.rooms.node, WindowSeconds: int(matchStatsWindow / time.Second), Queues: queues}, err)
	})
	a.operator("GET "+path+"/nodes", "metrics.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		nodes, err := a.hostNodes(r.Context())
		return Respond(w, nodes, err)
	})
}

func writeMatchQueueMetrics(w io.Writer, queues []matchQueueView) {
	const wait = "astra_matchmaking_wait_seconds"
	const cancel = "astra_matchmaking_cancel_latency_seconds"
	fmt.Fprint(w, "# TYPE astra_matchmaking_queued_groups gauge\n"+
		"# TYPE astra_matchmaking_in_flight_groups gauge\n"+
		"# TYPE astra_matchmaking_oldest_queued_seconds gauge\n"+
		"# TYPE "+wait+" histogram\n"+
		"# TYPE "+cancel+" histogram\n")
	for _, queue := range queues {
		fmt.Fprintf(w, "astra_matchmaking_queued_groups{mode=%q} %d\n"+
			"astra_matchmaking_in_flight_groups{mode=%q} %d\n", queue.Mode, queue.QueuedGroups, queue.Mode, queue.InFlightGroups)
		var oldest float64
		if queue.OldestQueueSeconds != nil {
			oldest = *queue.OldestQueueSeconds
		}
		fmt.Fprintf(w, "astra_matchmaking_oldest_queued_seconds{mode=%q} %g\n", queue.Mode, oldest)
		writeMatchLatencyMetric(w, wait, queue.Mode, queue.waitTotal)
		writeMatchLatencyMetric(w, cancel, queue.Mode, queue.cancelTotal)
	}
}

func writeMatchLatencyMetric(w io.Writer, name, mode string, metric matchLatencyHistogram) {
	var cumulative uint64
	for i, limit := range matchLatencyBounds {
		cumulative += metric.buckets[i]
		fmt.Fprintf(w, "%s_bucket{mode=%q,le=\"%g\"} %d\n", name, mode, limit, cumulative)
	}
	fmt.Fprintf(w, "%s_bucket{mode=%q,le=\"+Inf\"} %d\n%s_sum{mode=%q} %g\n%s_count{mode=%q} %d\n",
		name, mode, metric.count, name, mode, metric.sum, name, mode, metric.count)
}
