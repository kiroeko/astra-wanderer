package backend

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func forwardTestAPI(client *http.Client) *API {
	return &API{
		rooms:  &Rooms{directory: &roomDirectory{client: client, key: [32]byte{1}}},
		logger: slog.New(slog.DiscardHandler),
	}
}

type observedForwardBody struct {
	io.ReadCloser
	reading chan struct{}
	eof     chan struct{}
}

func (b *observedForwardBody) Read(data []byte) (int, error) {
	select {
	case <-b.reading:
	default:
		close(b.reading)
	}
	n, err := b.ReadCloser.Read(data)
	if err == io.EOF {
		select {
		case <-b.eof:
		default:
			close(b.eof)
		}
	}
	return n, err
}

func TestForwardUnavailableWithSplitJSON(t *testing.T) {
	reading, eof := make(chan struct{}), make(chan struct{})
	dialed := make(chan bool, 1)
	transport := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		select {
		case <-eof:
			dialed <- true
		default:
			dialed <- false
		}
		return nil, errors.New("upstream closed")
	}}
	t.Cleanup(transport.CloseIdleConnections)
	api := forwardTestAPI(&http.Client{Transport: transport})
	const path = "/v1/rooms/example/reservations"
	entry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = &observedForwardBody{ReadCloser: r.Body, reading: reading, eof: eof}
		if err := api.forward(w, r, roomdirectory.Node{ID: "offline", API: "http://127.0.0.1:1"}); err != nil {
			api.writeError(w, path, err)
		}
	}))
	defer entry.Close()
	client, err := net.DialTimeout("tcp", entry.Listener.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	deadline := time.Now().Add(5 * time.Second)
	if err := client.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	body := `{"character_id":"split-request"}`
	if _, err := fmt.Fprintf(client, "POST %s HTTP/1.1\r\nHost: loopback\r\nConnection: close\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", path, len(body)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reading:
	case <-dialed:
		t.Fatal("upstream dial started before the client sent its body")
	case <-time.After(time.Until(deadline)):
		t.Fatal("entry did not start reading the split request")
	}
	if _, err := io.WriteString(client, body); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(client), &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("got HTTP %d, want 503", response.StatusCode)
	}
	result, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	var failure struct{ Code string }
	if err := json.Unmarshal(result, &failure); err != nil || failure.Code != "host_unavailable" {
		t.Fatalf("incomplete error response %q (%v)", result, err)
	}
	select {
	case afterEOF := <-dialed:
		if !afterEOF {
			t.Fatal("entry dialed upstream before the body was complete")
		}
	default:
		t.Fatal("entry returned without dialing the unavailable host")
	}
}

func TestForwardPreservesRequestAndRejectsOversizedJSON(t *testing.T) {
	type observedRequest struct {
		method, path, body string
		headers            http.Header
		length             int64
		chunked            bool
		readErr            error
	}
	observed := make(chan observedRequest, 3)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		observed <- observedRequest{r.Method, r.URL.RequestURI(), string(body), r.Header.Clone(),
			r.ContentLength, len(r.TransferEncoding) > 0, err}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"forwarded":true}`)
	}))
	defer upstream.Close()
	api := forwardTestAPI(upstream.Client())
	node := roomdirectory.Node{ID: "worker", API: upstream.URL}
	const path = "/v1/rooms/example/reservations?node=worker"
	const jsonBody = "{\n \"character_id\" : \"example\"\n}\n"
	jsonAtLimit := jsonBody + strings.Repeat(" ", maxJSONBodyBytes-len(jsonBody))
	for _, scenario := range []struct {
		method string
		body   string
	}{
		{method: http.MethodPost, body: jsonAtLimit},
		{method: http.MethodGet},
	} {
		t.Run(scenario.method, func(t *testing.T) {
			var body io.Reader
			if scenario.body != "" {
				body = strings.NewReader(scenario.body)
			}
			request := httptest.NewRequest(scenario.method, path, body)
			request.Header.Set("Authorization", "Bearer fixture")
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Idempotency-Key", "retry-key")
			request.Header.Set("X-Client-Only", "not forwarded")
			if body != nil {
				request.ContentLength = -1
				request.TransferEncoding = []string{"chunked"}
			}
			recorder := httptest.NewRecorder()
			if err := api.forward(recorder, request, node); err != nil {
				t.Fatal(err)
			}
			result := <-observed
			if result.readErr != nil || result.method != scenario.method || result.path != path || result.body != scenario.body ||
				result.length != int64(len(scenario.body)) || result.chunked {
				t.Fatalf("transport changed forwarded request: method %q path %q length %d (%v)",
					result.method, result.path, result.length, result.readErr)
			}
			for _, name := range []string{"Authorization", "Content-Type", "Idempotency-Key"} {
				if result.headers.Get(name) != request.Header.Get(name) {
					t.Fatalf("lost request header %s", name)
				}
			}
			if result.headers.Get("X-Client-Only") != "" || !api.rooms.directory.authenticated(&http.Request{Header: result.headers}) {
				t.Fatal("unexpected cross-host authorization headers")
			}
			if recorder.Code != http.StatusAccepted || recorder.Header().Get("Content-Type") != "application/json" ||
				recorder.Header().Get("Retry-After") != "2" || recorder.Body.String() != `{"forwarded":true}` {
				t.Fatalf("unexpected forwarded response: %d %v %q", recorder.Code, recorder.Header(), recorder.Body.String())
			}
		})
	}
	tooLarge := bytes.Repeat([]byte{' '}, maxJSONBodyBytes+1)
	err := api.forward(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, path, bytes.NewReader(tooLarge)), node)
	if !errors.Is(err, ErrInvalid) || len(observed) != 0 {
		t.Fatalf("oversized JSON reached the worker or returned the wrong error: %v", err)
	}
}
