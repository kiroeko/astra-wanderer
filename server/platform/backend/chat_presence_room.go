package backend

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"sync"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

const roomChatWatchLifetime = time.Minute

type roomChatWatches struct {
	refresh sync.Mutex
	mu      sync.Mutex
	rooms   map[string]roomChatWatch
}

type roomChatWatch struct {
	members map[string]string
	expires time.Time
}

// roomChatPresence authorizes the exact current transport link, rather than
// the reservation or the seat that a player may resume with a new link.
func (a *API) roomChatPresence(ctx context.Context, account, room, character string) (string, error) {
	if !ValidKey(character, 64) {
		return "", ErrInvalid
	}
	if err := a.store.ownsCharacter(ctx, account, character); err != nil {
		return "", err
	}
	members, err := a.readRoomChatMembers(ctx, room, character)
	if err != nil {
		return "", err
	}
	binding := members[character]
	if binding == "" {
		return "", ErrForbidden
	}
	return binding, nil
}

func (a *API) roomChatMembers(ctx context.Context, room string) (map[string]string, error) {
	return a.readRoomChatMembers(ctx, room, "")
}

func (a *API) readRoomChatMembers(ctx context.Context, room, character string) (map[string]string, error) {
	if !ValidKey(room, 64) {
		return nil, ErrInvalid
	}
	if d := a.rooms.directory; d != nil {
		view, err := a.rooms.lookup(ctx, room)
		if err != nil {
			return nil, err
		}
		if view.Node.ID != a.rooms.node.ID {
			path := "/internal/v1/rooms/" + room + "/chat-presence"
			if character != "" {
				path += "?character_id=" + character
			}
			return hostCall[map[string]string](ctx, d, view.Node, http.MethodGet, path, nil)
		}
	}
	return a.rooms.watchRoomChat(room, character)
}

func (a *API) registerRoomChatPresenceRoute(d *roomDirectory) {
	a.handle("GET /internal/v1/rooms/{room}/chat-presence", func(w http.ResponseWriter, r *http.Request) error {
		if !d.authenticated(r) {
			return ErrForbidden
		}
		room, character := r.PathValue("room"), r.URL.Query().Get("character_id")
		if !ValidKey(room, 64) || character != "" && !ValidKey(character, 64) {
			return ErrInvalid
		}
		members, err := a.rooms.watchRoomChat(room, character)
		return Respond(w, members, err)
	})
}

func (r *Rooms) watchRoomChat(id, character string) (map[string]string, error) {
	if !r.LeaseActive() {
		return nil, roomdirectory.ErrUnavailable
	}
	watch := &r.chatWatches
	watch.mu.Lock()
	defer watch.mu.Unlock()
	members, found := r.roomChatLinks(id)
	if !found {
		return nil, ErrNotFound
	}
	if character != "" && members[character] == "" {
		return nil, ErrForbidden
	}
	if watch.rooms == nil {
		watch.rooms = make(map[string]roomChatWatch)
	}
	now := time.Now()
	state := watch.rooms[id]
	if !now.Before(state.expires) {
		state.members = maps.Clone(members)
	}
	state.expires = now.Add(roomChatWatchLifetime)
	watch.rooms[id] = state
	return members, nil
}

func (r *Rooms) roomChatLinks(id string) (map[string]string, bool) {
	room, found := r.localRoom(id)
	if !found || room.Closed() {
		return nil, false
	}
	links := make(map[string]string)
	for _, member := range room.Members() {
		if member.State == netcode.MemberConnected {
			links[member.Principal] = fmt.Sprintf("%x-%x-%x", room.Epoch(), member.Actor, member.LinkVersion)
		}
	}
	return links, true
}

// Refresh watches only rooms that recently requested a roster. Send one topic
// update per changed room without doing any database work on the simulation tick.
func (r *Rooms) refreshRoomChatPresence(ctx context.Context) error {
	watch := &r.chatWatches
	watch.refresh.Lock()
	defer watch.refresh.Unlock()

	watch.mu.Lock()
	if len(watch.rooms) == 0 || r.store == nil || !r.LeaseActive() {
		watch.mu.Unlock()
		return nil
	}
	now := time.Now()
	var topics []string
	changed := make(map[string]map[string]string)
	for id, state := range watch.rooms {
		if !now.Before(state.expires) {
			delete(watch.rooms, id)
			continue
		}
		members, found := r.roomChatLinks(id)
		if !found || !maps.Equal(members, state.members) {
			topics = append(topics, chatPresenceTopic(chatChannel{scope: "room", key: id}))
			changed[id] = members
		}
	}
	watch.mu.Unlock()
	if len(topics) == 0 {
		return nil
	}
	if _, err := r.store.db.ExecContext(ctx, `INSERT INTO live_topics (topic)
		SELECT topic FROM unnest($1::text[]) AS changed(topic) ORDER BY topic
		ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1`, topics); err != nil {
		return err
	}
	watch.mu.Lock()
	defer watch.mu.Unlock()
	for id, members := range changed {
		if members == nil {
			delete(watch.rooms, id)
		} else {
			state := watch.rooms[id]
			state.members = members
			watch.rooms[id] = state
		}
	}
	return nil
}
