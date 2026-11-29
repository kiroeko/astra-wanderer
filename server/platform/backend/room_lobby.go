package backend

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	roomhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/rooms"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

const (
	maxRoomLobbyFilters = 64
	roomLobbyRecheck    = 3 * time.Second
)

type roomLobby struct {
	key     string
	query   roomdirectory.SearchQuery
	clients map[*liveClient]struct{} // guarded by liveHub.mu

	mu              sync.Mutex
	catalogRevision roomLobbyRevision
	checkedAt       time.Time
	frame           atomic.Pointer[roomLobbyFrame]
}

type roomLobbyRevision struct {
	scope, hosts uint64
}

func (l *roomLobby) topic() string {
	return roomLobbyTopic(l.query.Mode)
}

func roomLobbyTopic(mode string) string {
	if mode == "" {
		return publicRoomTopic
	}
	return roomdirectory.ModeTopic(mode)
}

func (l *roomLobby) revision(versions map[string]uint64) roomLobbyRevision {
	return roomLobbyRevision{scope: versions[l.topic()], hosts: versions[roomdirectory.Topic]}
}

type roomLobbyFrame struct {
	revision uint64
	order    []string
	rooms    map[string]json.RawMessage
	snapshot []byte
	patch    []byte
}

func (f *roomLobbyFrame) eventSince(previous uint64) (string, []byte) {
	if f.revision == previous+1 && f.patch != nil {
		return "rooms_patch", f.patch
	}
	return "rooms_snapshot", f.snapshot
}

func lobbyQueryKey(query roomdirectory.SearchQuery) string {
	values := url.Values{
		"mode": {query.Mode}, "sort": {query.Sort}, "limit": {strconv.Itoa(query.Limit)},
		"offset": {strconv.Itoa(query.Offset)}, "min_seats": {strconv.Itoa(query.MinSeats)},
	}
	for key, value := range query.Labels {
		values.Set("label."+key, value)
	}
	return values.Encode()
}

func (a *API) refreshRoomLobby(ctx context.Context, l *roomLobby, revision roomLobbyRevision, force bool) (_ *roomLobbyFrame, _ bool, err error) {
	started := time.Now()
	outcome := directorySkipped
	defer func() {
		if err != nil {
			outcome = classifyRoomDirectoryOutcome(err)
		}
		a.rooms.directoryMetrics.observePhaseOutcome(lobbyRefreshPhase, started, outcome)
	}()
	l.mu.Lock()
	defer l.mu.Unlock()
	previous := l.frame.Load()
	// A stream may have sampled a revision before another reader entered the
	// group. Keep a late refresh from republishing an older cache page.
	revision.scope = max(revision.scope, l.catalogRevision.scope)
	revision.hosts = max(revision.hosts, l.catalogRevision.hosts)
	if !force && previous != nil && revision == l.catalogRevision && time.Since(l.checkedAt) < roomLobbyRecheck {
		return previous, false, nil
	}
	// The subscribed catalog is public. An empty viewer never qualifies
	// for the owner exception used by the ordinary room list.
	readStarted := time.Now()
	visible, postgres, err := a.rooms.readPublicRoomDirectory(ctx, l.query, &revision)
	if postgres {
		a.live.lobbyQueries.Add(1)
	}
	a.rooms.directoryMetrics.observePhase(lobbyReadPhase, readStarted, err)
	if err != nil {
		return nil, false, err
	}
	projectionStarted := time.Now()
	next, err := buildRoomLobbyFrame(visible[:min(len(visible), l.query.Limit)], previous)
	if err != nil {
		a.rooms.directoryMetrics.observePhase(lobbyProjectionPhase, projectionStarted, err)
		return nil, false, err
	}
	l.catalogRevision, l.checkedAt = revision, time.Now()
	if next == previous {
		outcome = directoryUnchanged
		a.rooms.directoryMetrics.observePhaseOutcome(lobbyProjectionPhase, projectionStarted, outcome)
		return previous, false, nil
	}
	l.frame.Store(next)
	outcome = directoryChanged
	a.rooms.directoryMetrics.observePhaseOutcome(lobbyProjectionPhase, projectionStarted, outcome)
	return next, true, nil
}

func buildRoomLobbyFrame(rooms []roomdirectory.RoomView, previous *roomLobbyFrame) (*roomLobbyFrame, error) {
	next := &roomLobbyFrame{revision: 1, rooms: make(map[string]json.RawMessage, len(rooms)), order: make([]string, 0, len(rooms))}
	visible := make([]json.RawMessage, 0, len(rooms))
	for _, room := range rooms {
		data, err := json.Marshal(room)
		if err != nil {
			return nil, err
		}
		next.rooms[room.ID] = data
		next.order = append(next.order, room.ID)
		visible = append(visible, data)
	}
	if previous != nil {
		next.revision = previous.revision + 1
		patch := struct {
			Revision uint64            `json:"revision"`
			Upsert   []json.RawMessage `json:"upsert,omitempty"`
			Remove   []string          `json:"remove,omitempty"`
			Order    *[]string         `json:"order,omitempty"`
		}{Revision: next.revision}
		for _, id := range next.order {
			if !bytes.Equal(next.rooms[id], previous.rooms[id]) {
				patch.Upsert = append(patch.Upsert, next.rooms[id])
			}
		}
		for _, id := range previous.order {
			if next.rooms[id] == nil {
				patch.Remove = append(patch.Remove, id)
			}
		}
		if !slices.Equal(previous.order, next.order) {
			patch.Order = &next.order
		}
		if len(patch.Upsert) == 0 && len(patch.Remove) == 0 && patch.Order == nil {
			return previous, nil
		}
		data, err := json.Marshal(patch)
		if err != nil {
			return nil, err
		}
		next.patch = data
	}
	data, err := json.Marshal(struct {
		Revision uint64            `json:"revision"`
		Rooms    []json.RawMessage `json:"rooms"`
	}{next.revision, visible})
	if err != nil {
		return nil, err
	}
	next.snapshot = data
	return next, nil
}

func (h *liveHub) notifyLobby(lobby *roomLobby) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for client := range lobby.clients {
		select {
		case client.wake <- struct{}{}:
		default:
		}
	}
}

func (a *API) pollRoomLobbies(ctx context.Context, lobbies []*roomLobby, versions map[string]uint64) error {
	if len(lobbies) == 0 {
		return nil
	}
	slices.SortFunc(lobbies, func(a, b *roomLobby) int { return cmp.Compare(a.key, b.key) })
	var failures []error
	for range len(lobbies) {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		index := a.live.lobbyCursor % len(lobbies)
		a.live.lobbyCursor = (index + 1) % len(lobbies)
		lobby := lobbies[index]
		_, changed, err := a.refreshRoomLobby(ctx, lobby, lobby.revision(versions), false)
		if err != nil {
			failures = append(failures, err)
		} else if changed {
			a.live.notifyLobby(lobby)
		}
	}
	return errors.Join(failures...)
}

func (a *API) streamRoomLobby(w http.ResponseWriter, r *http.Request) error {
	setup, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	user, err := a.authenticate(r.WithContext(setup), "game")
	if err != nil {
		return err
	}
	query, err := roomhttp.ReadSearchQuery(r.URL.Query())
	if err != nil {
		return err
	}
	client, err := a.live.subscribe(user.ID, liveSubscription{lobby: &query})
	if err != nil {
		return err
	}
	defer a.live.unsubscribe(client)
	var revision roomLobbyRevision
	if a.rooms.directory != nil {
		versions := map[string]uint64{client.lobby.topic(): 0, roomdirectory.Topic: 0}
		if err := a.store.liveVersions(setup, versions); err != nil {
			return err
		}
		revision = client.lobby.revision(versions)
	}
	frame, changed, err := a.refreshRoomLobby(setup, client.lobby, revision, a.rooms.directory == nil)
	if err != nil {
		return err
	}
	cancel()
	if changed {
		a.live.notifyLobby(client.lobby)
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("Cache-Control", "no-store")
	writer := http.NewResponseController(w)
	if !writeLiveJSON(w, writer, "rooms_snapshot", frame.snapshot) {
		return nil
	}
	r, finishRealtime := a.beginRealtimeHTTP(w, writer, r, user, RealtimeSessionEvent{Transport: RealtimeDirectorySSE})
	reason := RealtimeDisconnected
	defer func() { finishRealtime(reason) }()
	last := frame.revision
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
		frame = client.lobby.frame.Load()
		if frame.revision == last && !ping {
			continue
		}
		if err := a.validateLive(r, user, false); err != nil {
			reason = realtimeFailureReason(err)
			return nil
		}
		if frame.revision == last {
			if !writeLive(w, writer, nil) {
				reason = RealtimeTransportError
				return nil
			}
		} else {
			// Only the newest frame is retained. If a slow connection
			// missed a patch, the complete view replaces its stale state.
			event, data := frame.eventSince(last)
			if !writeLiveJSON(w, writer, event, data) {
				reason = RealtimeTransportError
				return nil
			}
		}
		last = frame.revision
	}
}

func writeLiveJSON(w http.ResponseWriter, writer *http.ResponseController, event string, data []byte) bool {
	if err := writer.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return false
	}
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
		return false
	}
	return writer.Flush() == nil && writer.SetWriteDeadline(time.Time{}) == nil
}
