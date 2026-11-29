package backend

import (
	"context"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"sync"
	"time"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

const (
	overviewRoomLimit = 8
	overviewCountTTL  = 5 * time.Second
)

type dashboardPreviewMetrics struct {
	MeanStepMillis float64 `json:"mean_step_ms"`
	DroppedInputs  uint64  `json:"dropped_inputs"`
}

type dashboardPreview struct {
	ID           string                  `json:"id"`
	Name         string                  `json:"name"`
	Mode         string                  `json:"mode"`
	Capacity     int                     `json:"capacity"`
	Connected    int                     `json:"connected"`
	Reserved     int                     `json:"reserved"`
	Reconnecting int                     `json:"reconnecting"`
	Accepting    bool                    `json:"accepting"`
	Draining     bool                    `json:"draining"`
	Metrics      dashboardPreviewMetrics `json:"metrics"`
}

type dashboardCounts struct {
	Accounts       int       `json:"accounts"`
	Online         int       `json:"online"`
	QueuedGroups   int       `json:"queued_groups"`
	PendingRewards int       `json:"pending_rewards"`
	SampledAt      time.Time `json:"sampled_at"`
}

type dashboardCountCache struct {
	mu      sync.Mutex
	data    dashboardCounts
	err     error
	expires time.Time
}

func (a *API) operatorDashboardSummary(w http.ResponseWriter, r *http.Request, _ Identity) error {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(query) > 1 || len(query) == 1 &&
		(len(query["node"]) != 1 || !ValidKey(query.Get("node"), 64)) {
		return ErrInvalid
	}
	if forwarded, err := a.routeHost(w, r, query.Get("node")); forwarded || err != nil {
		return err
	}
	counts, err := a.cachedDashboardCounts(r.Context())
	if err != nil {
		return err
	}
	previews, active := a.rooms.dashboardPreviews()
	return Respond(w, struct {
		dashboardCounts
		Node        roomdirectory.Node `json:"node"`
		Draining    bool               `json:"draining"`
		Rooms       []dashboardPreview `json:"rooms"`
		ActiveRooms int                `json:"active_rooms"`
		Goroutines  int                `json:"goroutines"`
	}{counts, a.rooms.node, a.rooms.Draining(), previews, active, runtime.NumGoroutine()}, nil)
}

func (a *API) cachedDashboardCounts(ctx context.Context) (dashboardCounts, error) {
	cache := &a.overviewCounts
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if time.Now().Before(cache.expires) {
		return cache.data, cache.err
	}
	// A refresh belongs to the host, so a browser leaving the page cannot
	// cancel the snapshot awaited by other operators.
	read, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer stop()
	var data Dashboard
	cache.err = a.readDashboardDatabase(read, &data)
	now := time.Now().UTC()
	if cache.err != nil {
		cache.expires = now.Add(time.Second)
		return dashboardCounts{}, cache.err
	}
	cache.data = dashboardCounts{data.Accounts, data.Online, data.QueuedGroups, data.PendingRewards, now}
	cache.expires = now.Add(overviewCountTTL)
	return cache.data, nil
}

func (r *Rooms) dashboardPreviews() ([]dashboardPreview, int) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := make([]string, 0, overviewRoomLimit+1)
	active := 0
	for id, item := range r.items {
		if item.room.Closed() {
			continue
		}
		active++
		if len(ids) == overviewRoomLimit && id >= ids[len(ids)-1] {
			continue
		}
		ids = append(ids, id)
		slices.Sort(ids)
		if len(ids) > overviewRoomLimit {
			ids = ids[:overviewRoomLimit]
		}
	}
	previews := make([]dashboardPreview, 0, len(ids))
	for _, id := range ids {
		item := r.items[id]
		occupancy := item.room.Occupancy()
		metrics := item.room.Metrics()
		previews = append(previews, dashboardPreview{
			ID: id, Name: item.definition.Name, Mode: item.definition.Mode, Capacity: occupancy.Capacity,
			Connected: occupancy.Connected, Reserved: occupancy.Reserved, Reconnecting: occupancy.Reconnecting,
			Accepting: occupancy.Accepting && !r.draining && r.LeaseActive(), Draining: r.draining,
			Metrics: dashboardPreviewMetrics{metrics.MeanStepMillis, metrics.DroppedInputs},
		})
	}
	return previews, active
}
