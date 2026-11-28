package backend

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func nextPlatformEvent(t *testing.T, received <-chan PlatformEvent) PlatformEvent {
	t.Helper()
	select {
	case event := <-received:
		return event
	case <-time.After(3 * time.Second):
		t.Fatal("custom event was not delivered")
		return PlatformEvent{}
	}
}

func TestPlatformEventsQueueOwnershipAndCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	received := make(chan PlatformEvent, 4)
	release := make(chan struct{})
	events, err := NewPlatformEvents(ctx, PlatformEventOptions{
		QueueCapacity: 1, CallbackTimeout: time.Minute,
		Handlers: []PlatformEventHandler{func(work context.Context, event PlatformEvent) error {
			received <- event
			select {
			case <-release:
			case <-work.Done():
			}
			return work.Err()
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); events.Wait() }()
	submit, disconnect := context.WithCancel(ctx)
	input := EventData{Name: "runtime.one", Properties: map[string]string{"key": "original"}}
	if err := events.PublishRuntime(submit, input); err != nil {
		t.Fatal(err)
	}
	disconnect()
	first := nextPlatformEvent(t, received)
	if first.Source != EventFromRuntime || first.AccountID != "" || first.SessionID != "" || first.ReceivedAt.IsZero() {
		t.Fatalf("unexpected runtime metadata: %+v", first)
	}
	if err := events.PublishRuntime(submit, input); !errors.Is(err, context.Canceled) {
		t.Fatalf("disconnected publisher returned %v", err)
	}
	input.Name = "runtime.two"
	if err := events.PublishRuntime(ctx, input); err != nil {
		t.Fatal(err)
	}
	input.Properties["key"] = "edited"
	if err := events.PublishRuntime(ctx, input); !errors.Is(err, ErrEventBusy) {
		t.Fatalf("expected bounded queue, got %v", err)
	}
	release <- struct{}{}
	second := nextPlatformEvent(t, received)
	if second.Name != input.Name || second.Properties["key"] != "original" {
		t.Fatalf("queue retained its caller's map: %+v", second)
	}
	if err := events.PublishRuntime(ctx, input); err != nil {
		t.Fatal(err)
	}
	cancel()
	events.Wait()
	if err := events.PublishRuntime(t.Context(), input); !errors.Is(err, context.Canceled) {
		t.Fatalf("dispatcher accepted work after shutdown: %v", err)
	}
	if len(received) != 0 || events.Stats() != (PlatformEventStats{Accepted: 3, Busy: 1, ObserverFailures: 1}) {
		t.Fatalf("shutdown queue or accounting: %d received, %+v", len(received), events.Stats())
	}
}

func TestPlatformEventsHookDeadlineAndIsolation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	started := make(chan struct{})
	releaseHook := make(chan struct{})
	received := make(chan PlatformEvent, 1)
	events, err := NewPlatformEvents(ctx, PlatformEventOptions{
		QueueCapacity: 1, CallbackTimeout: 100 * time.Millisecond,
		BeforePlayer: func(work context.Context, event PlatformEvent) (EventData, error) {
			close(started)
			<-work.Done()
			<-releaseHook
			return event.EventData, nil
		},
		Handlers: []PlatformEventHandler{
			func(_ context.Context, e PlatformEvent) error {
				e.Properties["key"] = "mutated"
				panic("fixture")
			},
			func(_ context.Context, e PlatformEvent) error { received <- e; return nil },
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); events.Wait() }()
	data := EventData{Name: "event", Properties: map[string]string{"key": "original"}}
	request := PlatformEvent{Source: EventFromPlayer, EventData: data}
	done := make(chan error, 1)
	go func() { done <- events.publish(ctx, request) }()
	<-started
	if err := events.publish(ctx, request); !errors.Is(err, ErrEventBusy) {
		t.Fatalf("unbounded concurrent prevalidation: %v", err)
	}
	close(releaseHook)
	if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("late prevalidation admitted an event: %v", err)
	}
	if err := events.PublishRuntime(ctx, data); err != nil {
		t.Fatal(err)
	}
	if event := nextPlatformEvent(t, received); event.Properties["key"] != "original" ||
		events.Stats() != (PlatformEventStats{Accepted: 1, Busy: 1, ObserverFailures: 1}) {
		t.Fatalf("observers were not isolated: %+v, %+v", event, events.Stats())
	}
}

func TestPlatformEventLimits(t *testing.T) {
	limits := []EventData{{}, {Name: "invalid name"}, {Name: "ok", Properties: map[string]string{"": "value"}},
		{Name: "ok", Properties: map[string]string{"key": strings.Repeat("x", 257)}}}
	many := EventData{Name: "ok", Properties: map[string]string{}}
	for i := range 17 {
		many.Properties[string(rune('a'+i))] = ""
	}
	for _, data := range append(limits, many) {
		if err := (*PlatformEvents)(nil).PublishRuntime(t.Context(), data); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid input accepted without registration: %+v (%v)", data, err)
		}
	}
	if err := (*PlatformEvents)(nil).PublishRuntime(t.Context(), EventData{Name: "valid"}); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresPlatformEventsAuthenticatedHooks(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	received := make(chan PlatformEvent, 3)
	blocking, release := make(chan struct{}), make(chan struct{})
	var pre, post atomic.Int64
	events, err := NewPlatformEvents(ctx, PlatformEventOptions{
		QueueCapacity: 1,
		BeforePlayer: func(_ context.Context, event PlatformEvent) (EventData, error) {
			pre.Add(1)
			switch event.Name {
			case "forbidden":
				return EventData{}, ErrForbidden
			case "bad_rewrite":
				return EventData{Name: "invalid value"}, nil
			}
			return EventData{Name: "screen.opened", Properties: map[string]string{"view": event.Properties["view"]}}, nil
		},
		AfterPlayer: func(_ context.Context, event PlatformEvent) error {
			post.Add(1)
			event.Properties["view"] = "observer-owned copy"
			panic("after admission")
		},
		Handlers: []PlatformEventHandler{func(work context.Context, event PlatformEvent) error {
			if event.Name == "hold" {
				close(blocking)
				select {
				case <-release:
				case <-work.Done():
					return work.Err()
				}
			}
			received <- event
			return nil
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); events.Wait() }()
	api, err := NewAPI(store, &Rooms{}, APIOptions{Events: events,
		Templates: []CharacterTemplate{{Key: "idle", Name: "Idle", Initial: []byte("{}")}}})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api)
	defer server.Close()
	one, two := roomTestSession(t, ctx, store, Player, "game"), roomTestSession(t, ctx, store, Player, "game")
	op := roomTestSession(t, ctx, store, Operator, "operator")
	request := func(token, body string, status int) {
		t.Helper()
		roomTestRequest(t, ctx, server, http.MethodPost, "/v1/events", token, body, status, nil)
	}
	valid := `{"name":"screen","properties":{"view":"inventory"}}`
	request("", valid, http.StatusUnauthorized)
	request(op.AccessToken, valid, http.StatusForbidden)
	for _, field := range []string{"source", "account_id", "session_id", "received_at"} {
		request(one.AccessToken, `{"name":"screen","`+field+`":"spoof"}`, http.StatusBadRequest)
	}
	request(one.AccessToken, `{"name":"forbidden"}`, http.StatusForbidden)
	request(one.AccessToken, `{"name":"bad_rewrite"}`, http.StatusBadRequest)
	for _, s := range []Session{one, two} {
		request(s.AccessToken, valid, http.StatusNoContent)
		event := nextPlatformEvent(t, received)
		if event.Source != EventFromPlayer || event.AccountID != s.ID || event.SessionID != s.SessionID || event.ReceivedAt.IsZero() ||
			event.Name != "screen.opened" || event.Properties["view"] != "inventory" {
			t.Fatalf("incorrect delivery: %+v", event)
		}
	}
	if err := events.PublishRuntime(ctx, EventData{Name: "internal"}); err != nil {
		t.Fatal(err)
	}
	if event := nextPlatformEvent(t, received); event.Source != EventFromRuntime || event.Name != "internal" ||
		pre.Load() != 4 || post.Load() != 2 || events.Stats().ObserverFailures != 2 {
		t.Fatalf("hook boundaries: %+v, before=%d, after=%d, %+v", event, pre.Load(), post.Load(), events.Stats())
	}
	if err := events.PublishRuntime(ctx, EventData{Name: "hold"}); err != nil {
		t.Fatal(err)
	}
	<-blocking
	request(one.AccessToken, valid, http.StatusNoContent)
	var busy struct{ Code string }
	roomTestRequest(t, ctx, server, http.MethodPost, "/v1/events", two.AccessToken, valid, http.StatusTooManyRequests, &busy)
	if busy.Code != "events_busy" || post.Load() != 3 || events.Stats().Busy != 1 {
		t.Fatalf("HTTP overload handling: %+v, after=%d, %+v", busy, post.Load(), events.Stats())
	}
	close(release)
	if nextPlatformEvent(t, received).Name != "hold" || nextPlatformEvent(t, received).AccountID != one.ID {
		t.Fatal("expected hold and the admitted player's event in queue order")
	}
}
