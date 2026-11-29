package backend

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/configs"
)

const configTopicPrefix = "config:"

const maxWatchedConfigs = 16

func configTopic(key string) string { return configTopicPrefix + key }

type configUpdate struct {
	Key      string           `json:"key"`
	Release  *configs.Release `json:"release"`
	Snapshot bool             `json:"snapshot"`
}

func (a *API) configUpdates(ctx context.Context, account string, keys []string, changed uint32,
	last []string, snapshot bool) ([]configUpdate, error) {
	var updates []configUpdate
	for index, key := range keys {
		if changed&(1<<index) == 0 {
			continue
		}
		release, err := a.store.Configs.Read(ctx, account, key)
		if err != nil && !errors.Is(err, configs.ErrNotFound) {
			return nil, err
		}
		update := configUpdate{Key: key, Snapshot: snapshot}
		version := release.ID
		if err == nil {
			update.Release = &release
			if release.Default {
				version = "default"
			}
		}
		if snapshot || version != last[index] {
			last[index] = version
			updates = append(updates, update)
		}
	}
	return updates, nil
}

func (a *API) streamConfigs(w http.ResponseWriter, r *http.Request) error {
	keys := r.URL.Query()["key"]
	if len(keys) == 0 || len(keys) > maxWatchedConfigs {
		return ErrInvalid
	}
	watches := make([]liveWatch, 0, len(keys))
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		if !ValidKey(key, 48) || seen[key] {
			return ErrInvalid
		}
		seen[key] = true
		watches = append(watches, liveWatch{topic: configTopic(key)})
	}

	setup, finish := context.WithTimeout(r.Context(), 4*time.Second)
	defer finish()
	user, err := a.authenticate(r.WithContext(setup), "game")
	if err != nil {
		return err
	}
	client, err := a.live.subscribe(user.ID, liveSubscription{watches: watches})
	if err != nil {
		return err
	}
	defer a.live.unsubscribe(client)
	last := make([]string, len(keys))
	initial, err := a.configUpdates(setup, user.ID, keys, (1<<len(keys))-1, last, true)
	if err != nil {
		return err
	}
	finish()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	writer := http.NewResponseController(w)
	if !writeConfigUpdates(w, writer, initial) {
		return nil
	}
	r, finishRealtime := a.beginRealtimeHTTP(w, writer, r, user, RealtimeSessionEvent{Transport: RealtimeConfigSSE})
	reason := RealtimeDisconnected
	defer func() { finishRealtime(reason) }()
	keepalive := time.NewTicker(12 * time.Second)
	defer keepalive.Stop()
	for {
		var mask uint32
		select {
		case <-r.Context().Done():
			return nil
		case <-a.live.done:
			reason = RealtimeHostShutdown
			return nil
		case <-client.wake:
			mask = client.updates.Swap(0)
			if mask == 0 {
				continue
			}
		case <-keepalive.C:
		}
		if err := a.validateLive(r, user, false); err != nil {
			reason = realtimeFailureReason(err)
			return nil
		}
		if mask == 0 {
			if !writeLive(w, writer, nil) {
				reason = RealtimeTransportError
				return nil
			}
			continue
		}
		active, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		updates, err := a.configUpdates(active, user.ID, keys, mask, last, false)
		cancel()
		if err != nil || !writeConfigUpdates(w, writer, updates) {
			reason = realtimeFailureReason(err)
			return nil
		}
	}
}

func writeConfigUpdates(w http.ResponseWriter, writer *http.ResponseController, updates []configUpdate) bool {
	for _, update := range updates {
		payload, err := json.Marshal(update)
		if err != nil || !writeLiveJSON(w, writer, "config", payload) {
			return false
		}
	}
	return true
}
