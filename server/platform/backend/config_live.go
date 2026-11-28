package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"time"
)

const configTopicPrefix = "config:"
const maxWatchedConfigs = 16

func configTopic(key string) string { return configTopicPrefix + key }

// Scheduled changes wake watchers once they become effective. The queue flag,
// release and topic revision live in PostgreSQL so any host can deliver the notice.
func (s *Store) activateConfigNotices(ctx context.Context) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		rows, err := tx.QueryContext(ctx, `SELECT id, config_key FROM config_releases
			WHERE notice_pending = TRUE AND effective_at <= statement_timestamp()
			ORDER BY effective_at, id LIMIT 128 FOR UPDATE SKIP LOCKED`)
		if err != nil {
			return struct{}{}, err
		}
		defer rows.Close()
		var ids []int64
		topics := make(map[string]struct{})
		for rows.Next() {
			var id int64
			var key string
			if err := rows.Scan(&id, &key); err != nil {
				return struct{}{}, err
			}
			ids = append(ids, id)
			topics[configTopic(key)] = struct{}{}
		}
		if err := rows.Err(); err != nil || len(ids) == 0 {
			return struct{}{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE config_releases SET notice_pending = FALSE WHERE id = ANY($1)`, ids); err != nil {
			return struct{}{}, err
		}
		for _, topic := range slices.Sorted(maps.Keys(topics)) {
			if err := markLive(ctx, tx, topic); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, nil
	})
	return err
}

type configUpdate struct {
	Key      string         `json:"key"`
	Release  *ConfigRelease `json:"release"`
	Snapshot bool           `json:"snapshot"`
}

func (a *API) configUpdates(ctx context.Context, account string, keys []string, changed uint32,
	last []string, snapshot bool) ([]configUpdate, error) {
	var updates []configUpdate
	for index, key := range keys {
		if changed&(1<<index) == 0 {
			continue
		}
		release, err := a.store.ReadConfig(ctx, account, key)
		if err != nil && !errors.Is(err, ErrNotFound) {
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
