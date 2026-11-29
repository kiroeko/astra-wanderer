package backend

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

const (
	livePollInterval      = 750 * time.Millisecond
	liveReconcileInterval = 3 * time.Second
	liveWakeDebounce      = 25 * time.Millisecond
	maxPendingLiveTopics  = 256
)

type liveWakeQueue struct {
	mu      sync.Mutex
	topics  map[string]struct{}
	all     bool
	pending chan struct{}
}

func (q *liveWakeQueue) notice(topic string) {
	q.mu.Lock()
	if !q.all {
		if _, exists := q.topics[topic]; topic == "" || (!exists && len(q.topics) == maxPendingLiveTopics) {
			q.all, q.topics = true, nil
		} else {
			if q.topics == nil {
				q.topics = make(map[string]struct{})
			}
			q.topics[topic] = struct{}{}
		}
	}
	q.mu.Unlock()
	select {
	case q.pending <- struct{}{}:
	default:
	}
}

func (q *liveWakeQueue) take() (map[string]struct{}, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	topics, all := q.topics, q.all
	q.topics, q.all = nil, false
	return topics, all
}

func (a *API) RunLive(ctx context.Context) {
	defer close(a.live.done)
	wakes := liveWakeQueue{}
	if a.liveBus != nil {
		var workers sync.WaitGroup
		run, stop := context.WithCancel(ctx)
		defer func() {
			stop()
			workers.Wait()
		}()
		wakes.pending = make(chan struct{}, 1)
		workers.Go(func() { a.store.RunLivePublisher(run, a.liveBus.Publish, a.logger) })
		workers.Go(func() { a.runLiveSubscriber(run, &wakes) })
	}
	ticker := time.NewTicker(livePollInterval)
	defer ticker.Stop()
	timedTopics := map[string]struct{}{presenceTopic: {}}
	if a.rooms.directory == nil {
		timedTopics[roomdirectory.Topic] = struct{}{}
	}
	var lastReconcile time.Time
	var flush <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if !a.live.busConnected.Load() || now.Sub(lastReconcile) >= liveReconcileInterval {
				a.runLiveRefresh(ctx, nil, true)
				lastReconcile = now
			} else {
				a.runLiveRefresh(ctx, timedTopics, true)
			}
		case <-wakes.pending:
			if flush == nil {
				flush = time.After(liveWakeDebounce)
			}
		case <-flush:
			flush = nil
			topics, all := wakes.take()
			if all {
				a.runLiveRefresh(ctx, nil, true)
				lastReconcile = time.Now()
			} else if len(topics) != 0 {
				a.runLiveRefresh(ctx, topics, false)
			}
		}
	}
}

func (a *API) runLiveRefresh(ctx context.Context, topics map[string]struct{}, timers bool) {
	poll, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	worked, err := a.refreshLive(poll, topics, timers)
	switch {
	case worked && topics == nil:
		a.live.reconciles.Add(1)
	case worked && !timers:
		a.live.busPolls.Add(1)
	}
	if err != nil && ctx.Err() == nil {
		a.logger.Warn("Live updates delayed", "error", err)
	}
}

func (a *API) runLiveSubscriber(ctx context.Context, wakes *liveWakeQueue) {
	for ctx.Err() == nil {
		_ = a.liveBus.Subscribe(ctx, func(topic string) {
			if topic == "" {
				a.live.busConnected.Store(true)
			}
			wakes.notice(topic)
		})
		if a.live.busConnected.Swap(false) && ctx.Err() == nil {
			wakes.notice("")
			a.logger.Warn("Live notification connection lost; using database polling")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (h *liveHub) writeMetrics(w io.Writer) {
	connected := 0
	if h.busConnected.Load() {
		connected = 1
	}
	fmt.Fprintf(w, "# TYPE astra_live_redis_connected gauge\nastra_live_redis_connected %d\n", connected)
	fmt.Fprintln(w, "# TYPE astra_live_polls_total counter")
	fmt.Fprintf(w, "astra_live_polls_total{source=\"redis\"} %d\nastra_live_polls_total{source=\"reconcile\"} %d\n",
		h.busPolls.Load(), h.reconciles.Load())
	fmt.Fprintf(w, "# TYPE astra_room_lobby_queries_total counter\nastra_room_lobby_queries_total %d\n", h.lobbyQueries.Load())
}
