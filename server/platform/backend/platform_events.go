package backend

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// EventData is the portion of a custom platform event chosen by the publisher.
type EventData struct {
	Name       string            `json:"name"`
	Properties map[string]string `json:"properties,omitempty"`
}

func (d EventData) validate() error {
	if !ValidKey(d.Name, 64) || len(d.Properties) > 16 {
		return ErrInvalid
	}
	for key, value := range d.Properties {
		if !ValidKey(key, 48) || len(value) > 256 || !utf8.ValidString(value) {
			return ErrInvalid
		}
	}
	return nil
}

type EventSource string

const (
	EventFromPlayer  EventSource = "player"
	EventFromRuntime EventSource = "runtime"
)

type PlatformEvent struct {
	EventData
	Source               EventSource
	AccountID, SessionID string
	ReceivedAt           time.Time
	Realtime             *RealtimeSessionEvent
}

func (e PlatformEvent) clone() PlatformEvent {
	e.Properties = maps.Clone(e.Properties)
	if e.Realtime != nil {
		realtime := *e.Realtime
		e.Realtime = &realtime
	}
	return e
}

type PlatformEventHandler func(context.Context, PlatformEvent) error

// Registration is immutable once the dispatcher starts. BeforePlayer can
// return a replacement payload or a backend error. AfterPlayer observes admission.
type PlatformEventOptions struct {
	QueueCapacity   int
	CallbackTimeout time.Duration
	BeforePlayer    func(context.Context, PlatformEvent) (EventData, error)
	AfterPlayer     PlatformEventHandler
	Handlers        []PlatformEventHandler
	Logger          *slog.Logger
}

type PlatformEventStats struct {
	Accepted, Busy, ObserverFailures uint64
}

type PlatformEvents struct {
	options  PlatformEventOptions
	lifetime context.Context
	queue    chan PlatformEvent
	hooks    chan struct{}
	done     chan struct{}
	accepted atomic.Uint64
	busy     atomic.Uint64
	failures atomic.Uint64
}

var ErrEventBusy = &HTTPError{Status: http.StatusTooManyRequests, Code: "events_busy", Message: "event dispatcher is busy"}

func NewPlatformEvents(lifetime context.Context, options PlatformEventOptions) (*PlatformEvents, error) {
	if options.QueueCapacity == 0 {
		options.QueueCapacity = 128
	}
	if options.CallbackTimeout == 0 {
		options.CallbackTimeout = 2 * time.Second
	}
	if lifetime == nil || options.QueueCapacity < 1 || options.QueueCapacity > 4096 ||
		options.CallbackTimeout <= 0 || options.CallbackTimeout > time.Minute {
		return nil, ErrInvalid
	}
	for _, handler := range options.Handlers {
		if handler == nil {
			return nil, ErrInvalid
		}
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	options.Handlers = slices.Clone(options.Handlers)
	e := &PlatformEvents{options: options, lifetime: lifetime, done: make(chan struct{})}
	if options.BeforePlayer != nil || options.AfterPlayer != nil {
		e.hooks = make(chan struct{}, options.QueueCapacity)
	}
	if len(options.Handlers) > 0 {
		e.queue = make(chan PlatformEvent, options.QueueCapacity)
		go e.run()
	} else {
		close(e.done)
	}
	return e, nil
}

// Wait waits for the delivery worker to exit after the owner cancels its context.
func (e *PlatformEvents) Wait() { <-e.done }

func (e *PlatformEvents) Stats() PlatformEventStats {
	return PlatformEventStats{Accepted: e.accepted.Load(), Busy: e.busy.Load(), ObserverFailures: e.failures.Load()}
}

func (a *API) submitPlatformEvent(w http.ResponseWriter, r *http.Request, user Identity) error {
	var data EventData
	if err := ReadJSON(w, r, &data); err != nil {
		return err
	}
	if err := a.events.publish(r.Context(), PlatformEvent{EventData: data, Source: EventFromPlayer,
		AccountID: user.ID, SessionID: user.SessionID, ReceivedAt: time.Now().UTC()}); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// PublishRuntime dispatches a trusted process-local event without player hooks.
func (e *PlatformEvents) PublishRuntime(ctx context.Context, data EventData) error {
	return e.publish(ctx, PlatformEvent{EventData: data, Source: EventFromRuntime, ReceivedAt: time.Now().UTC()})
}

func (e *PlatformEvents) publish(ctx context.Context, event PlatformEvent) error {
	if ctx == nil {
		return ErrInvalid
	}
	if err := event.EventData.validate(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// A host without any event registration still validates incoming events.
	if e == nil {
		return nil
	}
	if err := e.lifetime.Err(); err != nil {
		return err
	}
	player := event.Source == EventFromPlayer
	if player && e.hooks != nil {
		select {
		case e.hooks <- struct{}{}:
			defer func() { <-e.hooks }()
		default:
			e.busy.Add(1)
			return ErrEventBusy
		}
	}
	if player && e.options.BeforePlayer != nil {
		var replacement EventData
		err := e.callback(ctx, func(work context.Context) error {
			var err error
			replacement, err = e.options.BeforePlayer(work, event.clone())
			return err
		})
		if err != nil {
			return err
		}
		if err := replacement.validate(); err != nil {
			return err
		}
		event.EventData = replacement
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := e.lifetime.Err(); err != nil {
		return err
	}
	if e.queue != nil {
		select {
		case e.queue <- event.clone():
		default:
			e.busy.Add(1)
			return ErrEventBusy
		}
	}
	e.accepted.Add(1)
	if player && e.options.AfterPlayer != nil {
		e.observe(ctx, "after_player", e.options.AfterPlayer, event)
	}
	return nil
}

func (e *PlatformEvents) run() {
	defer close(e.done)
	for {
		select {
		case <-e.lifetime.Done():
			return
		case event := <-e.queue:
			for _, handler := range e.options.Handlers {
				if e.lifetime.Err() != nil {
					return
				}
				e.observe(e.lifetime, "delivery", handler, event)
			}
		}
	}
}

func (e *PlatformEvents) observe(ctx context.Context, stage string, handler PlatformEventHandler, event PlatformEvent) {
	err := e.callback(ctx, func(work context.Context) error { return handler(work, event.clone()) })
	if err != nil {
		e.failures.Add(1)
		e.options.Logger.Warn("Platform event callback failed", "stage", stage, "event", event.Name)
	}
}

func (e *PlatformEvents) callback(ctx context.Context, invoke func(context.Context) error) (err error) {
	work, cancel := context.WithTimeout(ctx, e.options.CallbackTimeout)
	stop := context.AfterFunc(e.lifetime, cancel)
	defer stop()
	defer cancel()
	defer func() {
		if recover() != nil {
			err = errors.New("platform event callback panicked")
		}
	}()
	if err := invoke(work); err != nil {
		return err
	}
	return work.Err()
}
