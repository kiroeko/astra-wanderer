package backend

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type chatPresenceGroup struct {
	refs   int // Guarded by the live hub mutex.
	roster atomic.Pointer[chatPresenceRoster]
	room   roomPresenceAuthority // Only the live polling goroutine reads or writes this.
}

type roomPresenceAuthority struct {
	links    map[string]string
	checked  time.Time
	revision uint64
}

type roomPresenceRead struct {
	key      chatPresenceKey
	group    *chatPresenceGroup
	links    map[string]string
	revision uint64
	err      error
}

type chatPresenceSnapshot struct {
	Self           chatPresenceMember   `json:"self"`
	Members        []chatPresenceMember `json:"members"`
	SubscriptionID string               `json:"subscription_id,omitempty"`
	Delivery       chatDeliveryMode     `json:"delivery,omitempty"`
}

type chatPresenceDelta struct {
	Joins  []chatPresenceMember `json:"joins"`
	Leaves []chatPresenceMember `json:"leaves"`
}

func diffChatPresence(before, after []chatPresenceMember) chatPresenceDelta {
	delta := chatPresenceDelta{Joins: []chatPresenceMember{}, Leaves: []chatPresenceMember{}}
	// Both rosters are ordered by their opaque IDs.
	for len(before) != 0 && len(after) != 0 {
		switch id := cmp.Compare(before[0].ID, after[0].ID); {
		case id < 0:
			delta.Leaves, before = append(delta.Leaves, before[0]), before[1:]
		case id > 0:
			delta.Joins, after = append(delta.Joins, after[0]), after[1:]
		default:
			if before[0] != after[0] {
				delta.Joins = append(delta.Joins, after[0])
			}
			before, after = before[1:], after[1:]
		}
	}
	delta.Joins = append(delta.Joins, after...)
	delta.Leaves = append(delta.Leaves, before...)
	return delta
}

func (a *API) chatPresenceRosters(ctx context.Context, keys []chatPresenceKey, groups map[chatPresenceKey][]*liveClient,
	versions map[string]uint64) (map[chatPresenceKey]*chatPresenceRoster, error) {
	rosters := make(map[chatPresenceKey]*chatPresenceRoster, len(keys))
	for _, key := range keys {
		rosters[key] = &chatPresenceRoster{sessions: make(map[string]chatPresenceSlot), members: []chatPresenceMember{}}
	}
	if err := a.store.readChatPresence(ctx, keys, rosters); err != nil {
		return nil, err
	}
	var rooms []roomPresenceRead
	now := time.Now()
	for _, key := range keys {
		if key.scope != "room" || len(rosters[key].sessions) == 0 {
			continue
		}
		var group *chatPresenceGroup
		if watchers := groups[key]; len(watchers) != 0 {
			group = watchers[0].chatGroup
		}
		revision, noticed := versions[key.topic()]
		if group != nil && now.Sub(group.room.checked) < liveReconcileInterval && (!noticed || revision == group.room.revision) {
			filterChatPresenceLinks(rosters[key], group.room.links)
			continue
		}
		rooms = append(rooms, roomPresenceRead{key: key, group: group, revision: revision})
	}
	// One authoritative check serves all viewers of the same room. Limit
	// concurrent host requests so a directory failure leaves HTTP capacity.
	for batch := range slices.Chunk(rooms, 8) {
		var checks sync.WaitGroup
		for i := range batch {
			read := &batch[i]
			checks.Go(func() {
				probe, done := context.WithTimeout(ctx, 300*time.Millisecond)
				defer done()
				read.links, read.err = a.roomChatMembers(probe, read.key.channel)
			})
		}
		checks.Wait()
		for _, read := range batch {
			if read.err != nil && !errors.Is(read.err, ErrNotFound) {
				if read.group == nil {
					return nil, read.err
				}
				// A delayed or unreachable host did not report an empty room.
				// Suppress this update and retry without touching other channels.
				delete(rosters, read.key)
				continue
			}
			filterChatPresenceLinks(rosters[read.key], read.links)
			if read.group != nil {
				read.group.room = roomPresenceAuthority{read.links, now, read.revision}
			}
		}
	}
	for _, roster := range rosters {
		for _, slot := range roster.sessions {
			if !slot.hidden {
				roster.members = append(roster.members, slot.member)
			}
		}
		slices.SortFunc(roster.members, func(a, b chatPresenceMember) int { return cmp.Compare(a.ID, b.ID) })
	}
	return rosters, nil
}

func filterChatPresenceLinks(roster *chatPresenceRoster, links map[string]string) {
	maps.DeleteFunc(roster.sessions, func(_ string, slot chatPresenceSlot) bool {
		return slot.binding != links[slot.character]
	})
}

func (a *API) pollChatPresence(ctx context.Context, clients []*liveClient, selected map[string]struct{},
	versions map[string]uint64, timers bool) (bool, error) {
	groups := make(map[chatPresenceKey][]*liveClient)
	for _, client := range clients {
		if client.chatGroup != nil && client.chatActive.Load() && (timers || watchesTopic(selected, client.chatKey.topic()) ||
			watchesTopic(selected, chatTopic(chatChannel{scope: client.chatKey.scope, key: client.chatKey.channel}))) {
			groups[client.chatKey] = append(groups[client.chatKey], client)
		}
	}
	if len(groups) == 0 {
		return false, nil
	}
	rosters, err := a.chatPresenceRosters(ctx, slices.Collect(maps.Keys(groups)), groups, versions)
	if err != nil {
		return true, err
	}
	for key, roster := range rosters {
		watchers := groups[key]
		group := watchers[0].chatGroup
		if old := group.roster.Load(); old != nil && maps.Equal(old.sessions, roster.sessions) {
			continue
		}
		group.roster.Store(roster)
		for _, client := range watchers {
			select {
			case client.wake <- struct{}{}:
			default:
			}
		}
	}
	return true, nil
}

func (a *API) registerChatPresenceRoute() {
	a.Protect("POST /v1/chat/{scope}/{channel}/presence/messages", a.postJoinedChat)
	const pattern = "GET /v1/chat/{scope}/{channel}/presence/live"
	a.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if err := a.streamChatPresence(w, r); err != nil {
			a.writeError(w, pattern, err)
		}
	})
}

func (a *API) streamChatPresence(w http.ResponseWriter, r *http.Request) error {
	setup, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	user, err := a.authenticate(r.WithContext(setup), "game")
	if err != nil {
		return err
	}
	_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	access, ok := tokenHash(token)
	if !ok {
		return ErrUnauthorized
	}
	channel, err := parseChatChannel(r.PathValue("scope"), r.PathValue("channel"), user.ID)
	if err != nil {
		return err
	}
	query := r.URL.Query()
	hidden, character := query.Get("hidden"), query.Get("character_id")
	delivery := chatDeliveryMode(query.Get("delivery"))
	if delivery != "" && delivery != chatPersistent && delivery != chatTemporary {
		return ErrInvalid
	}
	if hidden != "" && hidden != "true" && hidden != "false" || character != "" && channel.scope != "room" {
		return ErrInvalid
	}
	binding, err := a.chatPresenceBinding(setup, user.ID, character, channel)
	if err != nil {
		return err
	}
	key := presenceKey(channel)
	options := liveSubscription{chatPresence: &key}
	if delivery != "" {
		options.watches = []liveWatch{{topic: chatDeliveryTopic(channel), event: chatDeliveryEvent}}
	}
	client, err := a.live.subscribe(user.ID, options)
	if err != nil {
		return err
	}
	owner := rand.Text()
	joined := false
	defer func() {
		a.live.unsubscribe(client)
		if !joined {
			return
		}
		cleanup, done := context.WithTimeout(context.WithoutCancel(r.Context()), time.Second)
		defer done()
		_ = a.store.leaveChatPresence(cleanup, key, user.SessionID, owner)
	}()
	if err := a.store.joinChatPresence(setup, key, user, access, owner, binding, character, hidden == "true", delivery); err != nil {
		return err
	}
	joined = true
	rosters, err := a.chatPresenceRosters(setup, []chatPresenceKey{key}, nil, nil)
	if err != nil {
		return err
	}
	current := rosters[key]
	self := current.sessions[user.SessionID]
	if self.owner != owner {
		return ErrForbidden
	}
	snapshot := chatPresenceSnapshot{Self: self.member, Members: current.members}
	var reader *chatDeliveryReader
	if delivery != "" {
		snapshot.SubscriptionID, snapshot.Delivery = owner, delivery
		reader = &chatDeliveryReader{user: user, owner: owner, character: character, binding: binding}
	}
	initial, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	client.chatActive.Store(true)
	cancel()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	writer := http.NewResponseController(w)
	if !writeLiveJSON(w, writer, "snapshot", initial) {
		return nil
	}
	r, finishRealtime := a.beginRealtimeHTTP(w, writer, r, user, RealtimeSessionEvent{ID: owner, Transport: RealtimeChatSSE,
		ChannelScope: key.scope, Channel: key.channel, PresenceID: self.member.ID})
	reason := RealtimeTransportError
	defer func() { finishRealtime(reason) }()
	reason = a.runChatPresenceStream(w, writer, r, user.SessionID, owner, client, current, reader)
	return nil
}

func (a *API) runChatPresenceStream(w http.ResponseWriter, writer *http.ResponseController, r *http.Request,
	session, owner string, client *liveClient, current *chatPresenceRoster, reader *chatDeliveryReader) RealtimeEndReason {
	renew := time.NewTicker(chatPresenceRenew)
	defer renew.Stop()
	estimatedExpiry := time.Now().Add(chatPresenceLease)
	for {
		readMessages := false
		select {
		case <-r.Context().Done():
			return RealtimeDisconnected
		case <-a.live.done:
			return RealtimeHostShutdown
		case <-renew.C:
			ctx, cancel := context.WithTimeout(r.Context(), time.Second)
			err := a.store.renewChatPresence(ctx, client.chatKey, session, owner)
			cancel()
			if errors.Is(err, ErrUnauthorized) {
				writeLiveJSON(w, writer, "revoked", []byte("{}"))
				return RealtimeAuthorizationLost
			}
			if err != nil {
				if time.Now().Before(estimatedExpiry) {
					continue
				}
				return RealtimeLeaseExpired
			}
			estimatedExpiry = time.Now().Add(chatPresenceLease)
			if !writeLive(w, writer, nil) {
				return RealtimeTransportError
			}
			readMessages = reader != nil
		case <-client.wake:
			readMessages = reader != nil && client.updates.Swap(0) != 0
			if next := client.chatGroup.roster.Load(); next != nil {
				if next.sessions[session].owner != owner {
					if reader == nil {
						writeLiveJSON(w, writer, "revoked", []byte("{}"))
						return RealtimeAuthorizationLost
					}
					// A delivery wake may arrive before the shared roster catches
					// up with this connection. Recheck its authority directly.
					readMessages = true
				} else {
					delta := diffChatPresence(current.members, next.members)
					current = next
					if len(delta.Joins)+len(delta.Leaves) != 0 {
						payload, err := json.Marshal(delta)
						if err != nil || !writeLiveJSON(w, writer, "members", payload) {
							return RealtimeTransportError
						}
					}
				}
			}
		}
		if readMessages {
			messages, err := a.refreshChatDeliveries(r.Context(), client.chatKey, reader)
			if errors.Is(err, ErrForbidden) || errors.Is(err, ErrUnauthorized) || errors.Is(err, ErrNotFound) {
				writeLiveJSON(w, writer, "revoked", []byte("{}"))
				return RealtimeAuthorizationLost
			}
			if err == nil && !writeChatDeliveries(w, writer, messages) {
				return RealtimeTransportError
			}
		}
	}
}
