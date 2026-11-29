package backend

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type metricsScrapeKey struct {
	digest  [sha256.Size]byte
	enabled bool
}

func newMetricsScrapeKey(token string) metricsScrapeKey {
	return metricsScrapeKey{digest: sha256.Sum256([]byte(token)), enabled: token != ""}
}

// ValidMetricsScrapeToken validates the optional startup credential. An empty
// value leaves authentication entirely with the operator session API.
func ValidMetricsScrapeToken(token string) bool {
	if token == "" {
		return true
	}
	if len(token) < 32 || len(token) > 256 {
		return false
	}
	for i := range len(token) {
		if token[i] < '!' || token[i] > '~' {
			return false
		}
	}
	return true
}

func (key metricsScrapeKey) matches(r *http.Request) bool {
	if !key.enabled {
		return false
	}
	scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") || token == "" || !ValidMetricsScrapeToken(token) {
		return false
	}
	value := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(value[:], key.digest[:]) == 1
}

func (a *API) serveMetrics(w http.ResponseWriter, r *http.Request) error {
	node := r.URL.Query().Get("node")
	if a.metricsKey.matches(r) {
		if node != "" && node != a.rooms.node.ID || r.Header.Get(clusterHeader) != "" {
			return ErrForbidden
		}
	} else {
		user, err := a.authenticate(r, "operator")
		if err != nil {
			return err
		}
		if err := a.authorizeOperator(r.Context(), user, "metrics.read"); err != nil {
			return err
		}
		if forwarded, err := a.routeHost(w, r, node); forwarded || err != nil {
			return err
		}
	}

	data := a.localDashboard()
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	databaseErr := a.readDashboardDatabase(ctx, &data)
	var queues []matchQueueView
	if databaseErr == nil {
		queues, databaseErr = a.matcher.queueReport(ctx)
	}
	cancel()

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	databaseUp := 0
	if databaseErr == nil {
		databaseUp = 1
		fmt.Fprintf(w, "astra_accounts %d\nastra_online %d\nastra_rooms %d\nastra_pending_rewards %d\nastra_matchmaking_groups %d\n",
			data.Accounts, data.Online, len(data.Rooms), data.PendingRewards, data.QueuedGroups)
		writeMatchQueueMetrics(w, queues)
	} else {
		fmt.Fprintf(w, "astra_rooms %d\n", len(data.Rooms))
	}
	a.writeLocalGameMetrics(w, data)
	fmt.Fprintln(w, "# HELP astra_metrics_database_up Whether database-backed metrics could be collected during this scrape.\n# TYPE astra_metrics_database_up gauge")
	fmt.Fprintf(w, "astra_metrics_database_up %d\n", databaseUp)
	a.httpMetrics.write(w)
	writeDatabasePoolMetrics(w, a.store.db.Stats())
	if a.applicationMetrics != nil {
		a.applicationMetrics.writePrometheus(w)
	}
	return nil
}

func (a *API) writeLocalGameMetrics(w io.Writer, data Dashboard) {
	fmt.Fprintf(w, "# TYPE astra_local_room_analytics_failures_total counter\nastra_local_room_analytics_failures_total %d\n",
		a.rooms.LocalRoomAnalyticsFailures())
	if a.rooms.network != nil {
		writeTickDurations(w, a.rooms.network.TickDurations())
		writeReceiveQuotaMetrics(w, data.ReceiveQuota)
		writeSendMetrics(w, data.Send)
	}
	writeRegionMetrics(w, data.Rooms)
	a.live.writeMetrics(w)
	if d := a.rooms.directory; d != nil && d.placement.PublicDirectoryCache != nil {
		d.publicCacheMetrics.write(w)
	}
	a.rooms.directoryMetrics.write(w)
	writeHostResourcesMetrics(w, a.hostResources.Snapshot(), a.rooms.peerCount())
	if journal := data.EffectJournal; journal != nil {
		fmt.Fprintf(w, "astra_effect_journal_pending %d\nastra_effect_journal_capacity %d\n", journal.Pending, journal.MaxPending)
	}
	for _, room := range data.Rooms {
		fmt.Fprintf(w, "astra_room_tick{room=%q} %d\nastra_room_step_milliseconds{room=%q} %f\n"+
			"astra_room_dropped_inputs_total{room=%q} %d\n", room.ID, room.Metrics.Tick, room.ID,
			room.Metrics.MeanStepMillis, room.ID, room.Metrics.DroppedInputs)
		fmt.Fprintf(w, "astra_room_pong_replies_total{room=%q} %d\n"+
			"astra_room_rewind_views_total{room=%q} %d\nastra_room_rewind_fallbacks_total{room=%q} %d\n",
			room.ID, room.Metrics.PongReplies, room.ID, room.Metrics.ViewSamples, room.ID, room.Metrics.ViewFallbacks)
	}
}

func writeDatabasePoolMetrics(w io.Writer, stats sql.DBStats) {
	fmt.Fprintln(w, "# TYPE astra_postgres_pool_connections gauge")
	fmt.Fprintf(w, "astra_postgres_pool_connections{state=\"open\"} %d\n"+
		"astra_postgres_pool_connections{state=\"in_use\"} %d\n"+
		"astra_postgres_pool_connections{state=\"idle\"} %d\n"+
		"astra_postgres_pool_connections{state=\"limit\"} %d\n",
		stats.OpenConnections, stats.InUse, stats.Idle, stats.MaxOpenConnections)
	fmt.Fprintln(w, "# TYPE astra_postgres_pool_waits_total counter")
	fmt.Fprintf(w, "astra_postgres_pool_waits_total %d\n", stats.WaitCount)
	fmt.Fprintln(w, "# TYPE astra_postgres_pool_wait_seconds_total counter")
	fmt.Fprintf(w, "astra_postgres_pool_wait_seconds_total %g\n", stats.WaitDuration.Seconds())
	fmt.Fprintln(w, "# TYPE astra_postgres_pool_connections_closed_total counter")
	fmt.Fprintf(w, "astra_postgres_pool_connections_closed_total{cause=\"max_idle\"} %d\n"+
		"astra_postgres_pool_connections_closed_total{cause=\"max_idle_time\"} %d\n"+
		"astra_postgres_pool_connections_closed_total{cause=\"max_lifetime\"} %d\n",
		stats.MaxIdleClosed, stats.MaxIdleTimeClosed, stats.MaxLifetimeClosed)
}
