package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

const presenceTopic = "presence"

// This aggregate is computed when an unfiltered reader watches public rooms.
const publicRoomTopic = "rooms:public"
const maxLiveSubscriptionsPerAccount = 3

// LiveWakeBus carries hints. The empty topic marks an acknowledged subscription.
// Store revisions and projections determine which updates clients receive.
type LiveWakeBus interface {
	Publish(context.Context, string) error
	Subscribe(context.Context, func(string)) error
}

func chatTopic(channel chatChannel) string {
	return "chat:" + channel.scope + ":" + channel.key
}

type liveWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func markLive(ctx context.Context, db liveWriter, topic string) error {
	_, err := db.ExecContext(ctx, `INSERT INTO live_topics (topic) VALUES ($1)
		ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1`, topic)
	return err
}

func markLiveChange(ctx context.Context, db liveWriter, topic string, result sql.Result, err error) error {
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil || changed == 0 {
		return err
	}
	return markLive(ctx, db, topic)
}

type liveWatch struct{ topic, event string }

type liveSubscription struct {
	watches         []liveWatch
	lobby           *roomdirectory.SearchQuery
	presenceSession string
	chatPresence    *chatPresenceKey
}

type liveClient struct {
	account         string
	watches         []liveWatch
	updates         atomic.Uint32
	wake            chan struct{}
	lobby           *roomLobby
	presenceSession string
	presenceView    atomic.Pointer[presenceBaseline]
	chatKey         chatPresenceKey
	chatGroup       *chatPresenceGroup
	chatActive      atomic.Bool
	// Only the polling goroutine accesses the last topic revisions.
	last []uint64
}

type liveHub struct {
	mu           sync.Mutex
	clients      map[*liveClient]struct{}
	perAccount   map[string]int
	lobbies      map[string]*roomLobby
	chatGroups   map[chatPresenceKey]*chatPresenceGroup
	done         chan struct{}
	localCatalog string
	localVersion uint64
	lobbyCursor  int
	busConnected atomic.Bool
	busPolls     atomic.Uint64
	reconciles   atomic.Uint64
	lobbyQueries atomic.Uint64
}

func newLiveHub() *liveHub {
	return &liveHub{
		clients: make(map[*liveClient]struct{}), perAccount: make(map[string]int),
		lobbies: make(map[string]*roomLobby), done: make(chan struct{}),
		chatGroups: make(map[chatPresenceKey]*chatPresenceGroup),
	}
}

func (h *liveHub) subscribe(account string, options liveSubscription) (*liveClient, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.clients) >= 1024 || h.perAccount[account] >= maxLiveSubscriptionsPerAccount {
		return nil, errRateLimited
	}
	client := &liveClient{account: account, watches: options.watches, last: make([]uint64, len(options.watches)),
		presenceSession: options.presenceSession, wake: make(chan struct{}, 1)}
	if query := options.lobby; query != nil {
		key := lobbyQueryKey(*query)
		group := h.lobbies[key]
		if group == nil {
			if len(h.lobbies) >= maxRoomLobbyFilters {
				return nil, errRateLimited
			}
			group = &roomLobby{key: key, query: *query, clients: make(map[*liveClient]struct{})}
			h.lobbies[key] = group
		}
		client.lobby = group
		group.clients[client] = struct{}{}
	}
	if options.chatPresence != nil {
		key := *options.chatPresence
		group := h.chatGroups[key]
		if group == nil {
			group = &chatPresenceGroup{}
			h.chatGroups[key] = group
		}
		group.refs++
		client.chatKey, client.chatGroup = key, group
	}
	h.clients[client] = struct{}{}
	h.perAccount[account]++
	return client, nil
}

func (h *liveHub) unsubscribe(client *liveClient) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.clients, client)
	if group := client.lobby; group != nil {
		delete(group.clients, client)
		if len(group.clients) == 0 {
			delete(h.lobbies, group.key)
		}
	}
	if group := client.chatGroup; group != nil {
		group.refs--
		if group.refs == 0 {
			delete(h.chatGroups, client.chatKey)
		}
	}
	h.perAccount[client.account]--
	if h.perAccount[client.account] == 0 {
		delete(h.perAccount, client.account)
	}
}

func (a *API) pollLive(ctx context.Context) error {
	_, err := a.refreshLive(ctx, nil, true)
	return err
}

// A nil selection refreshes all watched topics. Scheduled releases and
// presence expiration also need to run when there are no incoming writes.
func (a *API) refreshLive(ctx context.Context, selected map[string]struct{}, timers bool) (bool, error) {
	controlWorked, controlErr := a.pollRealtimeDisconnects(ctx, selected)
	h := a.live
	h.mu.Lock()
	clients := slices.Collect(maps.Keys(h.clients))
	var lobbies []*roomLobby
	roomChanges := watchesPublicRooms(selected)
	allRoomChanges := watchesTopic(selected, roomdirectory.Topic)
	for _, lobby := range h.lobbies {
		topic := lobby.topic()
		if allRoomChanges || topic == publicRoomTopic && roomChanges || watchesTopic(selected, topic) {
			lobbies = append(lobbies, lobby)
		}
	}
	h.mu.Unlock()
	if len(clients) == 0 {
		return controlWorked, controlErr
	}
	topics := make(map[string]uint64)
	configsWatched := false
	presenceWatched := false
	checkPresence := watchesTopic(selected, presenceTopic)
	for _, lobby := range lobbies {
		topics[lobby.topic()] = 0
		topics[roomdirectory.Topic] = 0
	}
	for _, client := range clients {
		presenceWatched = presenceWatched || (checkPresence && client.presenceSession != "")
		if client.chatGroup != nil && client.chatActive.Load() && client.chatKey.scope == "room" {
			if topic := client.chatKey.topic(); watchesTopic(selected, topic) {
				topics[topic] = 0
			}
		}
		for _, watch := range client.watches {
			if watchesTopic(selected, watch.topic) || watch.topic == publicRoomTopic && roomChanges {
				topics[watch.topic] = 0
			}
			configsWatched = configsWatched || (timers && strings.HasPrefix(watch.topic, configTopicPrefix))
		}
	}
	var noticesErr error
	if configsWatched {
		noticesErr = a.store.Configs.ActivateDue(ctx)
	}
	_, localRoomWatch := topics[publicRoomTopic]
	localRooms := a.rooms.directory == nil && (len(lobbies) != 0 || localRoomWatch)
	if localRooms {
		// Standalone rooms have no persisted directory revisions.
		delete(topics, publicRoomTopic)
		delete(topics, roomdirectory.Topic)
		for _, lobby := range lobbies {
			delete(topics, lobby.topic())
		}
	}
	if err := a.store.liveVersions(ctx, topics); err != nil {
		return true, errors.Join(noticesErr, controlErr, err)
	}
	if localRooms {
		catalog, err := json.Marshal(a.rooms.List("", "", false))
		if err != nil {
			return true, errors.Join(noticesErr, controlErr, err)
		}
		if string(catalog) != h.localCatalog {
			h.localCatalog = string(catalog)
			h.localVersion++
		}
		for _, lobby := range lobbies {
			topics[lobby.topic()] = h.localVersion
		}
		if localRoomWatch {
			topics[publicRoomTopic] = h.localVersion
		}
	}
	for _, client := range clients {
		var changed uint32
		for index, watch := range client.watches {
			version, refreshed := topics[watch.topic]
			if refreshed && version != client.last[index] {
				client.last[index] = version
				changed |= 1 << index
			}
		}
		if changed != 0 {
			client.updates.Or(changed)
			select {
			case client.wake <- struct{}{}:
			default:
			}
		}
	}
	var presenceErr error
	if presenceWatched {
		presenceErr = a.pollPresence(ctx, clients)
	}
	lobbiesErr := a.pollRoomLobbies(ctx, lobbies, topics)
	chatWatched, chatErr := a.pollChatPresence(ctx, clients, selected, topics, timers)
	return controlWorked || configsWatched || len(topics) != 0 || presenceWatched || chatWatched,
		errors.Join(controlErr, noticesErr, presenceErr, lobbiesErr, chatErr)
}

func watchesTopic(selected map[string]struct{}, topic string) bool {
	_, watch := selected[topic]
	return selected == nil || watch
}

func watchesPublicRooms(selected map[string]struct{}) bool {
	if watchesTopic(selected, roomdirectory.Topic) {
		return true
	}
	for topic := range selected {
		if strings.HasPrefix(topic, roomdirectory.ModeTopicPrefix) {
			return true
		}
	}
	return false
}

func (s *Store) liveVersions(ctx context.Context, topics map[string]uint64) error {
	keys := slices.Sorted(maps.Keys(topics))
	for batch := range slices.Chunk(keys, 256) {
		if err := s.readLiveVersions(ctx, batch, topics); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) readLiveVersions(ctx context.Context, keys []string, topics map[string]uint64) error {
	statement := `SELECT topic, revision FROM live_topics WHERE topic = ANY($1)`
	args := []any{keys}
	if slices.Contains(keys, publicRoomTopic) {
		statement += ` UNION ALL SELECT $2, COALESCE(SUM(revision), 0) FROM live_topics
			WHERE topic = $3 OR topic LIKE $4`
		args = append(args, publicRoomTopic, roomdirectory.Topic, roomdirectory.ModeTopicPrefix+"%")
	}
	rows, err := s.db.QueryContext(ctx, statement, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var topic string
		var revision uint64
		if err := rows.Scan(&topic, &revision); err != nil {
			return err
		}
		topics[topic] = revision
	}
	return rows.Err()
}

func (a *API) registerLiveRoutes() {
	const pattern = "GET /v1/live"
	a.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if err := a.streamLive(w, r); err != nil {
			a.writeError(w, pattern, err)
		}
	})
	const lobby = "GET /v1/rooms/live"
	a.mux.HandleFunc(lobby, func(w http.ResponseWriter, r *http.Request) {
		if err := a.streamRoomLobby(w, r); err != nil {
			a.writeError(w, lobby, err)
		}
	})
	a.registerPresenceRoutes()
	a.registerChatPresenceRoute()
	const configs = "GET /v1/live/configs"
	a.mux.HandleFunc(configs, func(w http.ResponseWriter, r *http.Request) {
		if err := a.streamConfigs(w, r); err != nil {
			a.writeError(w, configs, err)
		}
	})
	const presence = "GET /v1/presence/live"
	a.mux.HandleFunc(presence, func(w http.ResponseWriter, r *http.Request) {
		if err := a.streamPresence(w, r); err != nil {
			a.writeError(w, presence, err)
		}
	})
}

func (a *API) streamLive(w http.ResponseWriter, r *http.Request) error {
	setup, done := context.WithTimeout(r.Context(), 4*time.Second)
	defer done()
	user, err := a.authenticate(r.WithContext(setup), "game")
	if err != nil {
		return err
	}
	query := r.URL.Query()
	watches := []liveWatch{{inbox.Topic(user.ID), "notifications"}, {matchmaking.Topic(user.ID), "matchmaking"}}
	switch query.Get("rooms") {
	case "", "true":
		watches = append(watches, liveWatch{publicRoomTopic, "rooms"})
	case "false":
	default:
		return ErrInvalid
	}
	scope, target := query.Get("scope"), query.Get("channel")
	if scope != "" || target != "" {
		r.SetPathValue("scope", scope)
		r.SetPathValue("channel", target)
		channel, err := a.authorizeLiveChat(r.WithContext(setup), user)
		if err != nil {
			return err
		}
		watches = append(watches, liveWatch{chatTopic(channel), "chat"})
	}
	online := query.Get("online_notifications")
	if online != "" && online != "true" && online != "false" {
		return ErrInvalid
	}
	if online == "true" {
		watches = append(watches, liveWatch{onlineInboxTopic(user.ID), "online_notifications"})
	}
	client, err := a.live.subscribe(user.ID, liveSubscription{watches: watches})
	if err != nil {
		return err
	}
	defer a.live.unsubscribe(client)
	var onlineID string
	if online == "true" {
		access, err := requestBearerHash(r)
		if err != nil {
			return err
		}
		onlineID, err = a.store.subscribeOnlineNotifications(setup, user, access)
		if err != nil {
			return err
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Second)
			defer cancel()
			a.store.closeOnlineNotifications(cleanup, onlineID)
		}()
	}
	done()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	writer := http.NewResponseController(w)
	if !writeLive(w, writer, []string{"ready"}) {
		return nil
	}
	r, finishRealtime := a.beginRealtimeHTTP(w, writer, r, user, RealtimeSessionEvent{Transport: RealtimeLobbySSE, ChannelScope: scope, Channel: target})
	reason := RealtimeDisconnected
	defer func() { finishRealtime(reason) }()
	keepalive := time.NewTicker(12 * time.Second)
	defer keepalive.Stop()
	for {
		var updates uint32
		renew := false
		select {
		case <-r.Context().Done():
			return nil
		case <-a.live.done:
			reason = RealtimeHostShutdown
			return nil
		case <-client.wake:
			updates = client.updates.Swap(0)
			if updates == 0 {
				continue
			}
		case <-keepalive.C:
			renew = true
		}
		if err := a.validateLive(r, user, scope != ""); err != nil {
			reason = realtimeFailureReason(err)
			return nil
		}
		if renew && onlineID != "" {
			ctx, cancel := context.WithTimeout(r.Context(), time.Second)
			err := a.store.renewOnlineNotifications(ctx, onlineID)
			cancel()
			if err != nil {
				reason = RealtimeLeaseExpired
				if errors.Is(err, ErrUnauthorized) {
					reason = RealtimeAuthorizationLost
				}
				return nil
			}
		}
		var events []string
		onlineChanged := false
		for index, watch := range client.watches {
			if updates&(1<<index) == 0 {
				continue
			}
			if watch.event == "online_notifications" {
				onlineChanged = true
			} else {
				events = append(events, watch.event)
			}
		}
		if (len(events) != 0 || !onlineChanged) && !writeLive(w, writer, events) {
			reason = RealtimeTransportError
			return nil
		}
		if onlineChanged && !a.writeOnlineNotificationEvents(r.Context(), w, writer, onlineID) {
			reason = RealtimeTransportError
			return nil
		}
	}
}

func (a *API) writeOnlineNotificationEvents(ctx context.Context, w http.ResponseWriter, writer *http.ResponseController, id string) bool {
	check, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	notifications, err := a.store.takeOnlineNotifications(check, id)
	if err != nil || len(notifications) == 0 {
		return err == nil
	}
	payload, err := json.Marshal(struct {
		Notifications []OnlineNotification `json:"notifications"`
	}{notifications})
	return err == nil && writeLiveJSON(w, writer, "online_notifications", payload)
}

func (a *API) authorizeLiveChat(r *http.Request, user Identity) (chatChannel, error) {
	channel, err := a.resolveChat(r, user)
	if err != nil {
		return chatChannel{}, err
	}
	return channel, checkChatAccess(r.Context(), a.store.db, user.ID, channel)
}

func (a *API) validateLive(r *http.Request, previous Identity, hasChat bool) error {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	check := r.WithContext(ctx)
	user, err := a.authenticate(check, "game")
	if err != nil {
		return err
	}
	if user.ID != previous.ID || user.SessionID != previous.SessionID {
		return ErrUnauthorized
	}
	if hasChat {
		_, err = a.authorizeLiveChat(check, user)
	}
	return err
}

func writeLive(w http.ResponseWriter, writer *http.ResponseController, events []string) bool {
	if err := writer.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return false
	}
	if len(events) == 0 {
		if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
			return false
		}
	}
	for _, event := range events {
		if _, err := fmt.Fprintf(w, "event: %s\ndata: {}\n\n", event); err != nil {
			return false
		}
	}
	return writer.Flush() == nil && writer.SetWriteDeadline(time.Time{}) == nil
}
