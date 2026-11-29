package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresOperatorGameSessionsAcrossHosts(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	cluster := rand.Text() + rand.Text()
	mode := useMatchPolicy("session-overview-"+rand.Text(), MatchPolicy{})
	entry, entryHTTP := disconnectTestHost(t, ctx, first, cluster, mode, nil, "", APIOptions{}, nil)
	var overviewUnavailable, disconnectUnavailable atomic.Bool
	worker, workerHTTP := disconnectTestHost(t, ctx, second, cluster, mode, nil, "", APIOptions{}, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == gameSessionConnectionsPath && overviewUnavailable.Load() ||
			r.URL.Path == realtimeDisconnectPath && disconnectUnavailable.Load() {
			http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			return true
		}
		return false
	})
	staff := roomTestSession(t, ctx, first, Operator, "operator")
	denied := roomTestSession(t, ctx, first, Operator, "operator")
	admin := roomTestSession(t, ctx, first, Admin, "operator")
	player, sibling := presenceTestSessions(t, ctx, first)
	const accountsPath = "/v1/admin/accounts/"
	const operatorReason = `{"reason":"Inspect this login"}`
	path := accountsPath + player.ID + "/game-sessions"
	roleTemplate := "read-only-" + strings.ToLower(rand.Text())
	roomTestRequest(t, ctx, entryHTTP, http.MethodPost, "/v1/admin/acl/templates", admin.AccessToken,
		fmt.Sprintf(`{"key":%q,"name":"Session fixture","permissions":["accounts.read"]}`, roleTemplate), http.StatusCreated, nil)
	roomTestRequest(t, ctx, entryHTTP, http.MethodPatch, accountsPath+denied.ID+"/access", admin.AccessToken,
		fmt.Sprintf(`{"previous":"","template":%q}`, roleTemplate), http.StatusNoContent, nil)
	roomTestRequest(t, ctx, entryHTTP, http.MethodGet, path, denied.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, entryHTTP, http.MethodGet, path, player.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, entryHTTP, http.MethodGet, accountsPath+staff.ID+"/game-sessions", staff.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, workerHTTP, http.MethodPost, gameSessionConnectionsPath, staff.AccessToken, "{}", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, entryHTTP, http.MethodGet, path+"?limit=101", staff.AccessToken, "", http.StatusBadRequest, nil)
	accountSecurityRequest(t, ctx, entryHTTP, denied.AccessToken, http.MethodPost, path+"/"+player.SessionID+"/disconnect",
		rand.Text(), operatorReason, http.StatusForbidden, nil)
	accountSecurityRequest(t, ctx, entryHTTP, staff.AccessToken, http.MethodPost, path+"/"+staff.SessionID+"/revoke",
		rand.Text(), operatorReason, http.StatusNotFound, nil)

	localFeed := openDisconnectFeed(t, ctx, entryHTTP, player)
	remoteFeed := openDisconnectFeed(t, ctx, workerHTTP, player)
	siblingFeed := openDisconnectFeed(t, ctx, workerHTTP, sibling)
	owner := realtimeSessionTarget{player.ID, player.SessionID}
	analyticsEventually(t, ctx, func() bool {
		return len(entry.realtimeHTTP.capture(owner)) == 1 && len(worker.realtimeHTTP.capture(owner)) == 1
	})
	var page operatorGameSessionsPage
	data := accountSecurityRequest(t, ctx, entryHTTP, staff.AccessToken, http.MethodGet, path+"?limit=1", "", "", http.StatusOK, &page)
	if !page.ConnectionsComplete || len(page.Sessions) != 1 || page.Next == "" {
		t.Fatalf("first game logins page: %s", data)
	}
	var next operatorGameSessionsPage
	roomTestRequest(t, ctx, workerHTTP, http.MethodGet, path+"?limit=1&after="+page.Next, staff.AccessToken, "", http.StatusOK, &next)
	if !next.ConnectionsComplete || len(next.Sessions) != 1 || next.Next != "" || next.Sessions[0].ID == page.Sessions[0].ID {
		t.Fatalf("next game logins page: %+v", next)
	}
	for _, login := range []operatorGameSession{page.Sessions[0], next.Sessions[0]} {
		wantCount := map[string]int{player.SessionID: 2, sibling.SessionID: 1}
		if count, exists := wantCount[login.ID]; !exists || login.SSEConnections != count || len(login.Rooms) != 0 ||
			login.CreatedAt.IsZero() || login.AccessExpires.IsZero() || login.RefreshExpires.IsZero() {
			t.Fatalf("session does not describe its own connections: %+v", login)
		}
	}
	if bytes.Contains(data, []byte(player.AccessToken)) || bytes.Contains(data, []byte(player.RefreshToken)) {
		t.Fatal("game session overview exposed a credential")
	}
	roomTestRequest(t, ctx, entryHTTP, http.MethodGet, accountsPath+denied.ID+"/game-sessions?after="+page.Next, staff.AccessToken, "", http.StatusBadRequest, nil)
	// Refreshable logins remain visible when their last access token expired.
	if _, err := first.db.ExecContext(ctx, `UPDATE auth_sessions SET access_expires = statement_timestamp() - INTERVAL '1 hour'
		WHERE id = $1`, sibling.SessionID); err != nil {
		t.Fatal(err)
	}
	overviewUnavailable.Store(true)
	var partial operatorGameSessionsPage
	roomTestRequest(t, ctx, entryHTTP, http.MethodGet, path, staff.AccessToken, "", http.StatusOK, &partial)
	if partial.ConnectionsComplete || len(partial.Sessions) != 2 || len(partial.UnavailableNodes) != 1 || partial.UnavailableNodes[0] != worker.rooms.node.ID {
		t.Fatalf("unavailable host did not produce a partial overview: %+v", partial)
	}
	for _, login := range partial.Sessions {
		if login.ID == player.SessionID && login.SSEConnections != 1 || login.ID == sibling.SessionID && login.AccessExpires.After(time.Now()) {
			t.Fatalf("partial overview disregarded a healthy host or refreshable login: %+v", login)
		}
	}
	if _, err := first.db.ExecContext(ctx, `UPDATE auth_sessions SET access_expires = $1 WHERE id = $2`, sibling.AccessExpires, sibling.SessionID); err != nil {
		t.Fatal(err)
	}

	path += "/" + player.SessionID + "/disconnect"
	key := rand.Text()
	disconnectUnavailable.Store(true)
	accountSecurityRequest(t, ctx, entryHTTP, staff.AccessToken, http.MethodPost, path, key, operatorReason, http.StatusServiceUnavailable, nil)
	disconnectUnavailable.Store(false)
	var captured RealtimeDisconnectResult
	accountSecurityRequest(t, ctx, entryHTTP, staff.AccessToken, http.MethodPost, path, key, operatorReason, http.StatusOK, &captured)
	if captured != (RealtimeDisconnectResult{SSE: 2}) {
		t.Fatalf("captured unexpected physical connections: %+v", captured)
	}
	go entry.RunLive(ctx)
	go worker.RunLive(ctx)
	awaitIntentionalDisconnect(t, localFeed.reader, DisconnectSessionRequested)
	awaitIntentionalDisconnect(t, remoteFeed.reader, DisconnectSessionRequested)
	newFeed := openDisconnectFeed(t, ctx, workerHTTP, player)
	disconnectUnavailable.Store(true)
	accountSecurityRequest(t, ctx, entryHTTP, staff.AccessToken, http.MethodPost, path, key, operatorReason, http.StatusOK, &captured)
	if captured.SSE != 2 {
		t.Fatalf("replay changed the original receipt: %+v", captured)
	}
	accountSecurityRequest(t, ctx, entryHTTP, staff.AccessToken, http.MethodPost, path, key, `{"reason":"Different request"}`, http.StatusConflict, nil)
	if _, err := second.Inbox.SendBatch(ctx, rand.Text(), rand.Text(), []inbox.Delivery{
		{AccountID: player.ID, Key: "marker", Kind: "session_fixture", Data: json.RawMessage(`{}`)},
	}); err != nil {
		t.Fatal(err)
	}
	awaitDisconnectFixtureEvent(t, newFeed.reader, "notifications")
	awaitDisconnectFixtureEvent(t, siblingFeed.reader, "notifications")
	var audits int
	if err := second.db.QueryRowContext(ctx, `SELECT count(*) FROM audit_log WHERE actor_id = $1 AND target = $2
		AND action = 'disconnect_game_session' AND details->'change'->>'session_id' = $3`, staff.ID, player.ID, player.SessionID).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("expected one scoped disconnect audit, got %d: %v", audits, err)
	}
}

func TestPostgresOperatorGameSessionStandaloneReceipt(t *testing.T) {
	store := testPostgresStore(t)
	ctx := t.Context()
	staff := roomTestSession(t, ctx, store, Operator, "operator")
	player, _ := presenceTestSessions(t, ctx, store)
	options := APIOptions{Templates: []CharacterTemplate{{Key: "fixture", Name: "Fixture", Initial: json.RawMessage(`{}`)}}}
	start := func() (*API, *httptest.Server) {
		t.Helper()
		api, err := NewAPI(store, &Rooms{node: roomdirectory.Node{ID: "single"}}, options)
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(api)
		t.Cleanup(server.Close)
		return api, server
	}
	api, server := start()
	owner := player.Identity
	linkID := rand.Text()
	register := func(on *API, id string) (context.Context, func()) {
		link, cancel := context.WithCancelCause(ctx)
		release := on.realtimeHTTP.register(id, owner, cancel)
		return link, func() { release(); cancel(nil) }
	}
	original, release := register(api, linkID)
	defer release()
	path := "/v1/admin/accounts/" + player.ID + "/game-sessions/" + player.SessionID + "/disconnect"
	key := rand.Text()
	assertReceipt := func(on *httptest.Server) {
		t.Helper()
		var captured RealtimeDisconnectResult
		accountSecurityRequest(t, ctx, on, staff.AccessToken, http.MethodPost, path, key,
			`{"reason":"Reconnect single-host login"}`, http.StatusOK, &captured)
		if captured != (RealtimeDisconnectResult{SSE: 1}) {
			t.Fatalf("local receipt: %+v", captured)
		}
	}
	assertReceipt(server)
	if context.Cause(original) != (realtimeDisconnectCause{DisconnectSessionRequested}) {
		t.Fatalf("expected original link to end: %v", context.Cause(original))
	}
	release()
	replacement, closeReplacement := register(api, rand.Text())
	defer closeReplacement()
	assertReceipt(server)
	if replacement.Err() != nil {
		t.Fatalf("retry closed a replacement: %v", context.Cause(replacement))
	}
	restarted, restartedHTTP := start()
	newProcessLink, closeNewProcess := register(restarted, linkID)
	defer closeNewProcess()
	assertReceipt(restartedHTTP)
	if newProcessLink.Err() != nil {
		t.Fatalf("retry used a former standalone incarnation: %v", context.Cause(newProcessLink))
	}
}
