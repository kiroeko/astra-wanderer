package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

func TestPostgresPlayerGuildProfileAndDirectoryAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	entry := httptest.NewServer(newScoreboardHTTPTestAPI(t, store, "guild-discovery-entry", nil))
	worker := httptest.NewServer(newScoreboardHTTPTestAPI(t, store, "guild-discovery-worker", nil))
	defer entry.Close()
	defer worker.Close()
	owner := roomTestSession(t, ctx, store, Player, "game")
	officer := roomTestSession(t, ctx, store, Player, "game")
	member := roomTestSession(t, ctx, store, Player, "game")
	visitor := roomTestSession(t, ctx, store, Player, "game")
	prefix := "Search-" + rand.Text()[:8]
	create := func(session Session, name string, open bool) guilds.Guild {
		t.Helper()
		var guild guilds.Guild
		body, err := json.Marshal(struct {
			Name string `json:"name"`
			Open bool   `json:"open"`
		}{name, open})
		if err != nil {
			t.Fatal(err)
		}
		roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/guilds", session.AccessToken, string(body), http.StatusOK, &guild)
		return guild
	}
	readMine := func(session Session) guilds.Guild {
		t.Helper()
		var current struct {
			Guild *guilds.Guild `json:"guild"`
		}
		roomTestRequest(t, ctx, worker, http.MethodGet, "/v1/guilds/current", session.AccessToken, "", http.StatusOK, &current)
		if current.Guild == nil {
			t.Fatal("expected an active guild")
		}
		return *current.Guild
	}
	patch := func(host *httptest.Server, session Session, guild guilds.Guild, changes map[string]any, status int) guilds.Guild {
		t.Helper()
		changes["revision"] = guild.Revision
		body, err := json.Marshal(changes)
		if err != nil {
			t.Fatal(err)
		}
		var updated guilds.Guild
		path := "/v1/guilds/" + guild.ID
		if status != http.StatusOK {
			roomTestRequest(t, ctx, host, http.MethodPatch, path, session.AccessToken, string(body), status, nil)
			return updated
		}
		roomTestRequest(t, ctx, host, http.MethodPatch, path, session.AccessToken, string(body), status, &updated)
		return updated
	}
	primary := create(owner, prefix+" Alpha", true)
	for _, player := range []Session{officer, member} {
		roomTestRequest(t, ctx, worker, http.MethodPost, "/v1/guilds/"+primary.ID+"/join", player.AccessToken, "", http.StatusOK, nil)
	}
	roomTestRequest(t, ctx, entry, http.MethodPatch, "/v1/guilds/"+primary.ID+"/members/"+officer.ID,
		owner.AccessToken, `{"role":"officer"}`, http.StatusNoContent, nil)
	if _, err := store.db.ExecContext(ctx, `UPDATE guilds SET metadata = '{"private_tag":true}' WHERE id = $1`, primary.ID); err != nil {
		t.Fatal(err)
	}
	current := readMine(owner)
	updated := patch(entry, owner, current, map[string]any{"name": prefix + " Renamed", "description": "募集探索队员",
		"language": "zh-CN", "avatar_url": "https://images.example.test/guild.png", "open": false}, http.StatusOK)
	if updated.Owner != owner.ID || updated.Revision == current.Revision || updated.Open || updated.Size != 3 ||
		updated.Description != "募集探索队员" || updated.Language != "zh-CN" || updated.Name != prefix+" Renamed" {
		t.Fatalf("unexpected public profile: %+v", updated)
	}
	patch(worker, owner, current, map[string]any{"open": true}, http.StatusConflict)
	patch(worker, member, updated, map[string]any{"description": "unauthorized"}, http.StatusForbidden)
	patch(worker, visitor, updated, map[string]any{"description": "unauthorized"}, http.StatusForbidden)
	patch(worker, owner, updated, map[string]any{"max_members": 2}, http.StatusBadRequest)
	patch(worker, owner, updated, map[string]any{"avatar_url": "file:///secret"}, http.StatusBadRequest)
	patch(worker, owner, updated, map[string]any{}, http.StatusBadRequest)
	var private bool
	if err := store.db.QueryRowContext(ctx, `SELECT (metadata->>'private_tag')::boolean FROM guilds WHERE id = $1`, primary.ID).
		Scan(&private); err != nil || !private {
		t.Fatalf("player edit did not preserve the operator metadata: %v", err)
	}
	cleared := patch(worker, officer, updated, map[string]any{"description": "", "avatar_url": ""}, http.StatusOK)
	if cleared.Description != "" || cleared.AvatarURL != "" || cleared.Language != updated.Language {
		t.Fatalf("a partial officer edit was not isolated to its fields: %+v", cleared)
	}
	roomTestRequest(t, ctx, worker, http.MethodPost, "/v1/guilds/"+primary.ID+"/join", visitor.AccessToken, "", http.StatusForbidden, nil)

	secondOwner := roomTestSession(t, ctx, store, Player, "game")
	second := patch(worker, secondOwner, create(secondOwner, prefix+" Beta", false), map[string]any{"language": "zh-cn"}, http.StatusOK)
	thirdOwner := roomTestSession(t, ctx, store, Player, "game")
	patch(worker, thirdOwner, create(thirdOwner, prefix+" Gamma", true), map[string]any{"language": "zh-CN"}, http.StatusOK)
	patch(worker, owner, cleared, map[string]any{"name": second.Name}, http.StatusConflict)
	query := url.Values{"search": {prefix}, "language": {"ZH-cn"}, "open": {"false"}, "limit": {"1"}}
	path := func() string { return "/v1/guilds?" + query.Encode() }
	requestPage := func(host *httptest.Server) guilds.DirectoryPage {
		t.Helper()
		var page guilds.DirectoryPage
		roomTestRequest(t, ctx, host, http.MethodGet, path(), visitor.AccessToken, "", http.StatusOK, &page)
		return page
	}
	expected := []string{primary.ID, second.ID}
	slices.Sort(expected)
	firstPage := requestPage(entry)
	if len(firstPage.Guilds) != 1 || firstPage.Guilds[0].ID != expected[0] || firstPage.NextCursor == "" {
		t.Fatalf("unexpected first page: %+v", firstPage)
	}
	query.Set("language", "zh-CN")
	query.Set("after", firstPage.NextCursor)
	nextPage := requestPage(worker)
	if len(nextPage.Guilds) != 1 || nextPage.Guilds[0].ID != expected[1] || nextPage.NextCursor != "" {
		t.Fatalf("unexpected next page: %+v", nextPage)
	}
	query.Set("min_size", "3")
	roomTestRequest(t, ctx, worker, http.MethodGet, path(), visitor.AccessToken, "", http.StatusBadRequest, nil)
	query.Del("after")
	query.Set("max_size", "3")
	matching := requestPage(worker)
	if len(matching.Guilds) != 1 || matching.Guilds[0].ID != primary.ID || matching.Guilds[0].Name != cleared.Name ||
		matching.Guilds[0].Revision != cleared.Revision || matching.Guilds[0].Members != nil || matching.NextCursor != "" {
		t.Fatalf("unexpected membership-filtered public results: %+v", matching)
	}
	query.Set("max_size", "2")
	roomTestRequest(t, ctx, entry, http.MethodGet, path(), visitor.AccessToken, "", http.StatusBadRequest, nil)
	query = url.Values{"search": {primary.ID}}
	exact := requestPage(entry)
	if len(exact.Guilds) != 1 || exact.Guilds[0].ID != primary.ID {
		t.Fatalf("exact ID search did not return its guild: %+v", exact)
	}
	patch(entry, owner, cleared, map[string]any{"open": true}, http.StatusOK)
	roomTestRequest(t, ctx, worker, http.MethodPost, "/v1/guilds/"+primary.ID+"/join", visitor.AccessToken, "", http.StatusOK, nil)
}
