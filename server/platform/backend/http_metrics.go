package backend

import (
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var httpLatencyBounds = [...]time.Duration{
	time.Millisecond, 5 * time.Millisecond, 10 * time.Millisecond, 25 * time.Millisecond, 50 * time.Millisecond,
	100 * time.Millisecond, 250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2500 * time.Millisecond,
	5 * time.Second, 10 * time.Second, 30 * time.Second,
}

type httpRouteKey struct{ method, path string }

type httpRouteSample struct {
	status        map[int]uint64
	buckets       [len(httpLatencyBounds)]uint64
	count         uint64
	latencyNanos  uint64
	requestBytes  uint64
	responseBytes uint64
}

type apiHTTPMetrics struct {
	inFlight atomic.Int64
	routeMu  sync.RWMutex
	routes   map[httpRouteKey]*httpRouteSample
	connMu   sync.Mutex
	conns    map[net.Conn]http.ConnState
	states   [3]int
}

func requestRoute(r *http.Request, preflight bool) httpRouteKey {
	if preflight {
		return httpRouteKey{"OPTIONS", "preflight"}
	}
	method := httpMetricMethod(r.Method)
	// ServeMux can place a concrete redirect path in Pattern for CONNECT.
	// All platform patterns start with one of these registered method tokens.
	registered, path, hasMethod := strings.Cut(r.Pattern, " ")
	if hasMethod && httpMetricMethod(registered) != "OTHER" && strings.HasPrefix(path, "/") {
		return httpRouteKey{method, path}
	}
	return httpRouteKey{method, "unmatched"}
}

func httpMetricMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodOptions:
		return method
	default:
		return "OTHER"
	}
}

func (m *apiHTTPMetrics) record(route httpRouteKey, status int, elapsed time.Duration, incoming, outgoing uint64) {
	bound, _ := slices.BinarySearch(httpLatencyBounds[:], elapsed)
	m.routeMu.Lock()
	defer m.routeMu.Unlock()
	if m.routes == nil {
		m.routes = make(map[httpRouteKey]*httpRouteSample)
	}
	sample := m.routes[route]
	if sample == nil {
		sample = &httpRouteSample{status: make(map[int]uint64)}
		m.routes[route] = sample
	}
	sample.status[status]++
	if bound < len(sample.buckets) {
		sample.buckets[bound]++
	}
	sample.count++
	sample.latencyNanos += uint64(elapsed)
	sample.requestBytes += incoming
	sample.responseBytes += outgoing
}

// ObserveHTTPConnection attaches to the production http.Server.ConnState.
// A connection map contains only current sockets and never becomes a label.
func (a *API) ObserveHTTPConnection(conn net.Conn, state http.ConnState) {
	m := &a.httpMetrics
	m.connMu.Lock()
	defer m.connMu.Unlock()
	if previous, tracked := m.conns[conn]; tracked {
		m.states[previous]--
	}
	if state < http.StateNew || state > http.StateIdle {
		delete(m.conns, conn)
		return
	}
	if m.conns == nil {
		m.conns = make(map[net.Conn]http.ConnState)
	}
	m.conns[conn] = state
	m.states[state]++
}

func (m *apiHTTPMetrics) write(w io.Writer) {
	m.routeMu.RLock()
	samples := make(map[httpRouteKey]httpRouteSample, len(m.routes))
	for route, sample := range m.routes {
		copy := *sample
		copy.status = maps.Clone(sample.status)
		samples[route] = copy
	}
	m.routeMu.RUnlock()
	m.connMu.Lock()
	states := m.states
	m.connMu.Unlock()
	routes := slices.Collect(maps.Keys(samples))
	sort.Slice(routes, func(i, j int) bool {
		if routes[i].method == routes[j].method {
			return routes[i].path < routes[j].path
		}
		return routes[i].method < routes[j].method
	})
	fmt.Fprintf(w, "# TYPE astra_http_requests_in_flight gauge\nastra_http_requests_in_flight %d\n", m.inFlight.Load())
	fmt.Fprintln(w, "# TYPE astra_http_connections gauge")
	for state, count := range states {
		fmt.Fprintf(w, "astra_http_connections{state=%q} %d\n", http.ConnState(state).String(), count)
	}
	writeHTTPRouteSamples(w, routes, samples)
}

func writeHTTPRouteSamples(w io.Writer, routes []httpRouteKey, samples map[httpRouteKey]httpRouteSample) {
	const requests = "astra_http_requests_total"
	const duration = "astra_http_request_duration_seconds"
	fmt.Fprintln(w, "# TYPE "+requests+" counter")
	for _, route := range routes {
		for _, status := range slices.Sorted(maps.Keys(samples[route].status)) {
			code := strconv.Itoa(status)
			if status == 0 {
				code = "aborted"
			}
			fmt.Fprintf(w, requests+"{method=%q,route=%q,status=%q} %d\n", route.method, route.path, code, samples[route].status[status])
		}
	}
	fmt.Fprintln(w, "# TYPE "+duration+" histogram")
	for _, route := range routes {
		sample := samples[route]
		var count uint64
		for i, upper := range httpLatencyBounds {
			count += sample.buckets[i]
			limit := strconv.FormatFloat(upper.Seconds(), 'f', -1, 64)
			fmt.Fprintf(w, duration+"_bucket{method=%q,route=%q,le=%q} %d\n", route.method, route.path, limit, count)
		}
		fmt.Fprintf(w, duration+"_bucket{method=%q,route=%q,le=\"+Inf\"} %d\n"+
			duration+"_sum{method=%q,route=%q} %g\n"+duration+"_count{method=%q,route=%q} %d\n",
			route.method, route.path, sample.count, route.method, route.path, float64(sample.latencyNanos)/float64(time.Second),
			route.method, route.path, sample.count)
	}
	fmt.Fprintln(w, "# HELP astra_http_request_body_bytes_total Body bytes read by HTTP handlers.\n# TYPE astra_http_request_body_bytes_total counter")
	for _, route := range routes {
		fmt.Fprintf(w, "astra_http_request_body_bytes_total{method=%q,route=%q} %d\n", route.method, route.path, samples[route].requestBytes)
	}
	fmt.Fprintln(w, "# HELP astra_http_response_body_bytes_total Body bytes accepted by the HTTP response writer.\n# TYPE astra_http_response_body_bytes_total counter")
	for _, route := range routes {
		fmt.Fprintf(w, "astra_http_response_body_bytes_total{method=%q,route=%q} %d\n", route.method, route.path, samples[route].responseBytes)
	}
}

type meteredRequestBody struct {
	io.ReadCloser
	bytes uint64
}

func (b *meteredRequestBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.bytes += uint64(n)
	return n, err
}

type meteredHTTPResponse struct {
	http.ResponseWriter
	status int
	bytes  uint64
}

func (w *meteredHTTPResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *meteredHTTPResponse) WriteHeader(status int) {
	w.ResponseWriter.WriteHeader(status)
	if w.status == 0 && (status >= 200 || status == http.StatusSwitchingProtocols) {
		w.status = status
	}
}

func (w *meteredHTTPResponse) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.bytes += uint64(n)
	return n, err
}

func (w *meteredHTTPResponse) ReadFrom(r io.Reader) (int64, error) {
	n, err := io.Copy(w.ResponseWriter, r)
	if w.status == 0 && n != 0 {
		w.status = http.StatusOK
	}
	w.bytes += uint64(n)
	return n, err
}

func (w *meteredHTTPResponse) Flush() { _ = w.FlushError() }

func (w *meteredHTTPResponse) FlushError() error {
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if err == nil && w.status == 0 {
		w.status = http.StatusOK
	}
	return err
}

// MaxBytesReader uses a private net/http writer hook to close the connection
// after an excessive request. Give it the underlying writer and meter reads
// through r.Body as usual.
func limitHTTPRequestBody(w http.ResponseWriter, r *http.Request, limit int64) io.ReadCloser {
	if measured, ok := w.(*meteredHTTPResponse); ok {
		w = measured.Unwrap()
	}
	return http.MaxBytesReader(w, r.Body, limit)
}
