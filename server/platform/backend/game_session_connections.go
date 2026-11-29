package backend

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"time"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type gameSessionRoom struct {
	ID        string `json:"room_id"`
	Character string `json:"character_id"`
	Node      string `json:"node_id"`
}

type gameSessionHostConnections struct {
	SSE   int               `json:"sse"`
	Rooms []gameSessionRoom `json:"rooms,omitempty"`
}

type gameSessionConnectionsRequest struct {
	Account     string   `json:"account_id"`
	Sessions    []string `json:"session_ids"`
	Incarnation string   `json:"incarnation"`
}

const gameSessionConnectionsPath = "/internal/v1/realtime/game-session-connections"

func (a *API) registerGameSessionConnectionsRouting(directory *roomDirectory) {
	a.handle("POST "+gameSessionConnectionsPath, func(w http.ResponseWriter, r *http.Request) error {
		if !directory.authenticated(r) {
			return ErrForbidden
		}
		var input gameSessionConnectionsRequest
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		if !ValidKey(input.Account, 64) || len(input.Sessions) == 0 || len(input.Sessions) > 100 ||
			input.Incarnation != directory.incarnation {
			return ErrInvalid
		}
		for _, session := range input.Sessions {
			if !ValidKey(session, 64) {
				return ErrInvalid
			}
		}
		connections, err := a.captureGameSessionConnections(r.Context(), input.Account, input.Sessions)
		return Respond(w, connections, err)
	})
}

func (r *realtimeHTTPRegistry) accountSessionCounts(account string, sessions []string) map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	counts := make(map[string]int)
	for _, link := range r.links {
		if link.owner.Account == account && slices.Contains(sessions, link.owner.Session) {
			counts[link.owner.Session]++
		}
	}
	return counts
}

func (a *API) captureGameSessionConnections(ctx context.Context, account string, sessions []string) (map[string]gameSessionHostConnections, error) {
	if !a.rooms.LeaseActive() {
		return nil, roomdirectory.ErrUnavailable
	}
	roomLinks, err := a.rooms.accountSessionSeatLinks(ctx, account, sessions)
	if err != nil {
		return nil, err
	}
	connections := make(map[string]gameSessionHostConnections)
	for session, count := range a.realtimeHTTP.accountSessionCounts(account, sessions) {
		connections[session] = gameSessionHostConnections{SSE: count}
	}
	for session, links := range roomLinks {
		item := connections[session]
		for _, link := range links {
			item.Rooms = append(item.Rooms, gameSessionRoom{link.Room, link.Character, a.rooms.node.ID})
		}
		connections[session] = item
	}
	return connections, nil
}

func (a *API) describeGameSessionConnections(ctx context.Context, account string, page *operatorGameSessionsPage) {
	if len(page.Sessions) == 0 {
		return
	}
	sessions := make([]string, len(page.Sessions))
	for i, item := range page.Sessions {
		sessions[i] = item.ID
	}
	merge := func(out map[string]gameSessionHostConnections, host string, err error) {
		if err != nil {
			page.ConnectionsComplete = false
			page.UnavailableNodes = append(page.UnavailableNodes, host)
			return
		}
		for i, session := range sessions {
			item := out[session]
			page.Sessions[i].SSEConnections += item.SSE
			page.Sessions[i].Rooms = append(page.Sessions[i].Rooms, item.Rooms...)
		}
	}
	work, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	directory := a.rooms.directory
	if directory == nil {
		out, err := a.captureGameSessionConnections(work, account, sessions)
		merge(out, a.rooms.node.ID, err)
		return
	}
	hosts, err := a.store.realtimeDisconnectHosts(work)
	if err != nil || !directory.active() {
		page.ConnectionsComplete = false
		return
	}
	for batch := range slices.Chunk(hosts, 8) {
		results := make([]map[string]gameSessionHostConnections, len(batch))
		failures := make([]error, len(batch))
		var calls sync.WaitGroup
		for i, host := range batch {
			calls.Go(func() {
				if host.node.ID == directory.node.ID && host.incarnation == directory.incarnation {
					results[i], failures[i] = a.captureGameSessionConnections(work, account, sessions)
					return
				}
				results[i], failures[i] = hostCall[map[string]gameSessionHostConnections](work, directory, host.node,
					http.MethodPost, gameSessionConnectionsPath, gameSessionConnectionsRequest{account, sessions, host.incarnation})
			})
		}
		calls.Wait()
		for i, host := range batch {
			merge(results[i], host.node.ID, failures[i])
		}
	}
}
