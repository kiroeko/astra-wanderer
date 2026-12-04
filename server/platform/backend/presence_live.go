package backend

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"time"
)

type presenceBaseline struct {
	Accounts []PresenceStatus `json:"accounts"`
}

type presenceDelta struct {
	Upsert []PresenceStatus `json:"upsert,omitempty"`
	Remove []string         `json:"remove,omitempty"`
}

func diffPresence(previous, current []PresenceStatus) presenceDelta {
	index := make(map[string]PresenceStatus, len(previous))
	for _, status := range previous {
		index[status.AccountID] = status
	}
	var delta presenceDelta
	for _, status := range current {
		if old, exists := index[status.AccountID]; !exists || old != status {
			delta.Upsert = append(delta.Upsert, status)
		}
		delete(index, status.AccountID)
	}
	delta.Remove = slices.Sorted(maps.Keys(index))
	return delta
}

func (a *API) pollPresence(ctx context.Context, clients []*liveClient) error {
	subscribers := make(map[string][]*liveClient)
	for _, client := range clients {
		if client.presenceSession != "" {
			subscribers[client.presenceSession] = append(subscribers[client.presenceSession], client)
		}
	}
	if len(subscribers) == 0 {
		return nil
	}
	snapshots, err := a.store.presenceSnapshots(ctx, slices.Sorted(maps.Keys(subscribers)), a.friends.RequireLiveSeat)
	if err != nil {
		return err
	}
	for session, watchers := range subscribers {
		current := snapshots[session]
		for _, client := range watchers {
			delivered := client.presenceView.Load()
			if delivered == nil || slices.Equal(delivered.Accounts, current) {
				continue
			}
			select {
			case client.wake <- struct{}{}:
			default:
			}
		}
	}
	return nil
}

func (a *API) streamPresence(w http.ResponseWriter, r *http.Request) error {
	setup, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	user, err := a.authenticate(r.WithContext(setup), "game")
	if err != nil {
		return err
	}
	if err := a.checkFriendAccess(setup, user.ID); err != nil {
		return err
	}
	client, err := a.live.subscribe(user.ID, liveSubscription{presenceSession: user.SessionID})
	if err != nil {
		return err
	}
	defer a.live.unsubscribe(client)
	current, err := a.store.followedPresence(setup, user, a.friends.RequireLiveSeat)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(presenceBaseline{Accounts: current})
	if err != nil {
		return err
	}
	cancel()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	writer := http.NewResponseController(w)
	if !writeLiveJSON(w, writer, "presence_snapshot", payload) {
		return nil
	}
	r, finishRealtime := a.beginRealtimeHTTP(w, writer, r, user, RealtimeSessionEvent{Transport: RealtimePresenceSSE})
	reason := RealtimeDisconnected
	defer func() { finishRealtime(reason) }()
	client.presenceView.Store(&presenceBaseline{Accounts: current})
	keepalive := time.NewTicker(12 * time.Second)
	defer keepalive.Stop()
	for {
		var ping bool
		select {
		case <-r.Context().Done():
			return nil
		case <-a.live.done:
			reason = RealtimeHostShutdown
			return nil
		case <-client.wake:
		case <-keepalive.C:
			ping = true
		}
		// The poller's read only wakes streams. Revalidate the bearer token
		// and query the current visible set before sending any account data.
		if err := a.validateLive(r, user, false); err != nil {
			reason = realtimeFailureReason(err)
			return nil
		}
		query, done := context.WithTimeout(r.Context(), 3*time.Second)
		next, err := a.store.followedPresence(query, user, a.friends.RequireLiveSeat)
		done()
		if err != nil {
			reason = realtimeFailureReason(err)
			return nil
		}
		delta := diffPresence(current, next)
		if len(delta.Upsert) == 0 && len(delta.Remove) == 0 {
			if ping && !writeLive(w, writer, nil) {
				reason = RealtimeTransportError
				return nil
			}
			continue
		}
		payload, err := json.Marshal(delta)
		if err != nil || !writeLiveJSON(w, writer, "presence_delta", payload) {
			reason = RealtimeTransportError
			return nil
		}
		current = next
		client.presenceView.Store(&presenceBaseline{Accounts: current})
	}
}
