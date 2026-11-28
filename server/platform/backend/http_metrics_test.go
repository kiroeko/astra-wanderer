package backend

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHTTPMetricsStableRouteStatusBodyAndForwarding(t *testing.T) {
	api := &API{mux: http.NewServeMux(), origin: "https://admin.example.test"}
	api.mux.HandleFunc("POST /v1/fixture/{id}", func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			t.Error(err)
		}
		status := http.StatusCreated
		if r.PathValue("id") == "private-failure" {
			status = http.StatusBadRequest
		}
		w.WriteHeader(status)
		_, _ = io.Copy(w, strings.NewReader("payload"))
	})
	api.mux.HandleFunc("GET /v1/fixture/{id}", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "application body")
	})
	server := httptest.NewUnstartedServer(api)
	server.Config.ConnState = api.ObserveHTTPConnection
	server.Start()
	defer server.Close()
	request := func(method, path, payload string, status int) string {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		if method == "OPTIONS" {
			req.Header.Set("Origin", api.origin)
		}
		response, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != status || response.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s got status=%d, body=%s, err=%v", method, response.StatusCode, body, err)
		}
		return string(body)
	}
	if got := request("POST", "/v1/fixture/private-success?session_id=hidden-query", "first", 201); got != "payload" {
		t.Fatalf("io.Copy response changed: %q", got)
	}
	request("POST", "/v1/fixture/private-failure", "second", 400)
	request("HEAD", "/v1/fixture/private-success", "", 200)
	request("OPTIONS", "/v1/unknown-preflight", "", 204)
	request("PRIVATE-VERB", "/private-junk-one", "", 404)
	request("DIFFERENT-PRIVATE-VERB", "/private-junk-two", "", 404)
	var output strings.Builder
	api.httpMetrics.write(&output)
	metrics := output.String()
	for _, expected := range []string{
		`astra_http_requests_total{method="POST",route="/v1/fixture/{id}",status="201"} 1`,
		`astra_http_requests_total{method="POST",route="/v1/fixture/{id}",status="400"} 1`,
		`astra_http_requests_total{method="OPTIONS",route="preflight",status="204"} 1`,
		`astra_http_requests_total{method="OTHER",route="unmatched",status="404"} 2`,
		`astra_http_request_duration_seconds_bucket{method="POST",route="/v1/fixture/{id}",le="+Inf"} 2`,
		`astra_http_request_duration_seconds_count{method="POST",route="/v1/fixture/{id}"} 2`,
		`astra_http_request_body_bytes_total{method="POST",route="/v1/fixture/{id}"} 11`,
		`astra_http_response_body_bytes_total{method="POST",route="/v1/fixture/{id}"} 14`,
		`astra_http_response_body_bytes_total{method="HEAD",route="/v1/fixture/{id}"} 0`,
	} {
		if !strings.Contains(metrics, expected+"\n") {
			t.Fatalf("missing %s\n%s", expected, metrics)
		}
	}
	if strings.Contains(strings.ToLower(metrics), "private-") || strings.Contains(metrics, "hidden-query") ||
		strings.Contains(metrics, "unknown-preflight") {
		t.Fatal("unstable HTTP request data appeared in a metrics label")
	}
}

func TestHTTPMetricsPreserveRequestLimitConnectionClose(t *testing.T) {
	api := &API{mux: http.NewServeMux()}
	api.mux.HandleFunc("POST /v1/fixture", func(w http.ResponseWriter, r *http.Request) {
		reader := limitHTTPRequestBody(w, r, 4)
		if _, err := io.ReadAll(reader); err == nil {
			t.Error("oversized request was accepted")
		}
		w.WriteHeader(http.StatusRequestEntityTooLarge)
	})
	server := httptest.NewServer(api)
	defer server.Close()
	response, err := server.Client().Post(server.URL+"/v1/fixture", "text/plain", strings.NewReader("too big"))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusRequestEntityTooLarge || !response.Close {
		t.Fatalf("oversized request lost server connection close: code=%d close=%t", response.StatusCode, response.Close)
	}
}
