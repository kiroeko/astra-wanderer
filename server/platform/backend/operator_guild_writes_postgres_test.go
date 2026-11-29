package backend

import (
	"crypto/rand"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

func TestPostgresOperatorGuildWrites(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	first, second := announcementTestAPI(t, store), announcementTestAPI(t, peer)
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	operator := roomTestSession(t, ctx, store, Operator, "operator")
	moderator := roomTestSession(t, ctx, store, Moderator, "operator")
	owner := roomTestSession(t, ctx, store, Player, "game")
	recruit := roomTestSession(t, ctx, store, Player, "game")
	another := roomTestSession(t, ctx, store, Player, "game")
	banned := roomTestSession(t, ctx, store, Player, "game")
	outsider := roomTestSession(t, ctx, store, Player, "game")
	setBan := func(account string, banned bool) {
		t.Helper()
		if _, err := store.db.ExecContext(ctx, `UPDATE accounts SET banned_until =
			CASE WHEN $2 THEN statement_timestamp() + interval '1 day' ELSE NULL END WHERE id = $1`, account, banned); err != nil {
			t.Fatal(err)
		}
	}
	setBan(banned.ID, true)
	guild, err := store.Guilds.Create(ctx, owner.ID, rand.Text(), false)
	if err != nil {
		t.Fatal(err)
	}
	otherGuild, err := store.Guilds.Create(ctx, outsider.ID, rand.Text(), false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Guilds.Invite(ctx, guild.ID, owner.ID, recruit.ID); err != nil {
		t.Fatal(err)
	}
	const reason = "公会运营测试"
	path := "/v1/admin/guilds/" + guild.ID
	send := func(host *API, actor Session, method, suffix, key string, body map[string]any, status int) *httptest.ResponseRecorder {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		recorder := announcementTestRequest(ctx, host, actor.AccessToken, method, path+suffix, key, data)
		requireAnnouncementStatus(t, recorder, status)
		return recorder
	}
	add := func(revision string, accounts ...string) map[string]any {
		return map[string]any{"revision": revision, "reason": reason, "accounts": accounts}
	}
	change := map[string]any{"revision": "1", "reason": reason, "name": otherGuild.Name}
	send(first, operator, "PATCH", "", "name-in-use", change, 409)
	name := rand.Text()
	change["name"], change["description"], change["language"] = name, "测试\n介绍", "zh-Hans"
	change["metadata"], change["open"], change["max_members"] = json.RawMessage(`{"hidden":"private-value","visible":true}`), false, 2
	send(first, moderator, "PATCH", "", "profile", change, 403)
	send(first, operator, "PATCH", "", "", change, 400)
	send(first, operator, "PATCH", "", "profile", change, 204)
	change["metadata"] = json.RawMessage(`{"visible":true,"hidden":"private-value"}`)
	send(second, operator, "PATCH", "", "profile", change, 204)
	change["metadata"] = json.RawMessage(`{"hidden":"changed","visible":true}`)
	send(second, operator, "PATCH", "", "profile", change, 409)

	// All accounts in a batch must qualify. Failed trials leave the capacity,
	// revision and any pending invitation available to the original member.
	send(second, operator, "POST", "/members", "too-many", add("2", recruit.ID, another.ID), 409)
	send(second, operator, "POST", "/members", "other-guild", add("2", recruit.ID, outsider.ID), 409)
	send(second, operator, "POST", "/members", "banned", add("2", recruit.ID, banned.ID), 403)
	send(second, operator, "POST", "/members", "missing", add("2", recruit.ID, "missing"), 404)
	var size, invites int
	if err := peer.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM guild_members WHERE guild_id = $1),
		(SELECT COUNT(*) FROM guild_invites WHERE guild_id = $1)`, guild.ID).Scan(&size, &invites); err != nil || size != 1 || invites != 1 {
		t.Fatalf("failed additions changed guild state: size %d; invites %d; error %v", size, invites, err)
	}
	data, err := json.Marshal(add("2", recruit.ID))
	if err != nil {
		t.Fatal(err)
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	start := make(chan struct{})
	for _, host := range []*API{first, second} {
		go func() {
			<-start
			responses <- announcementTestRequest(ctx, host, operator.AccessToken, "POST", path+"/members", "same-add", data)
		}()
	}
	close(start)
	for range 2 {
		result := <-responses
		requireAnnouncementStatus(t, result, 200)
		var receipt guilds.AddMembersReceipt
		if err := json.Unmarshal(result.Body.Bytes(), &receipt); err != nil || receipt != (guilds.AddMembersReceipt{Added: 1, Revision: "3"}) {
			t.Fatalf("incorrect add receipt %+v: %v", receipt, err)
		}
	}
	if err := peer.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM guild_invites WHERE guild_id = $1`, guild.ID).Scan(&invites); err != nil || invites != 0 {
		t.Fatalf("accepted invitation still exists: %d (%v)", invites, err)
	}
	send(first, operator, "PATCH", "", "capacity", map[string]any{"revision": "3", "reason": reason, "max_members": 1}, 409)
	send(first, operator, "PATCH", "/members/"+recruit.ID, "invalid-role", map[string]any{"revision": "3", "reason": reason, "role": "owner"}, 400)
	setBan(recruit.ID, true)
	send(first, operator, "PATCH", "/members/"+recruit.ID, "banned-promote", map[string]any{"revision": "3", "reason": reason, "role": "officer"}, 403)
	setBan(recruit.ID, false)
	send(second, operator, "PATCH", "/members/"+recruit.ID, "promote", map[string]any{"revision": "3", "reason": reason, "role": "officer"}, 204)
	send(first, operator, "PATCH", "/members/"+recruit.ID, "stale", map[string]any{"revision": "3", "reason": reason, "role": "member"}, 409)
	setBan(recruit.ID, true)
	send(first, operator, "PATCH", "/members/"+recruit.ID, "demote", map[string]any{"revision": "4", "reason": reason, "role": "member"}, 204)
	send(first, operator, "DELETE", "/members/"+owner.ID, "remove-owner", map[string]any{"revision": "5", "reason": reason}, 409)
	send(first, operator, "POST", "/owner", "banned-transfer", map[string]any{"revision": "5", "reason": reason, "account_id": recruit.ID}, 403)
	setBan(recruit.ID, false)
	send(first, operator, "POST", "/owner", "transfer", map[string]any{"revision": "5", "reason": reason, "account_id": recruit.ID}, 204)

	updated, err := peer.Guilds.Current(ctx, owner.ID)
	if err != nil || updated == nil || updated.Owner != recruit.ID || updated.Name != name || len(updated.Members) != 2 {
		t.Fatalf("guild state did not reach the second host: %+v (%v)", updated, err)
	}
	for _, member := range updated.Members {
		if (member.Account == owner.ID && member.Role != "officer") || (member.Account == recruit.ID && member.Role != "owner") {
			t.Fatalf("unexpected transfer roles: %+v", updated.Members)
		}
	}
	setBan(owner.ID, true)
	send(second, operator, "DELETE", "/members/"+owner.ID, "remove", map[string]any{"revision": "6", "reason": reason}, 204)
	send(first, operator, "DELETE", "", "forbidden-disband", map[string]any{"revision": "7", "reason": reason}, 403)
	send(first, admin, "DELETE", "", "disband", map[string]any{"revision": "7", "reason": reason}, 204)
	send(second, admin, "DELETE", "", "disband", map[string]any{"revision": "7", "reason": reason}, 204)
	if found, err := peer.Guilds.Current(ctx, recruit.ID); err != nil || found != nil {
		t.Fatalf("disband left a residual membership: %+v (%v)", found, err)
	}

	var count int
	var details string
	if err := peer.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(string_agg(details::text, ' '), '') FROM audit_log
		WHERE target = $1 AND action IN ('update_guild', 'add_guild_members', 'update_guild_member',
		'transfer_guild_owner', 'remove_guild_member', 'disband_guild')`, guild.ID).Scan(&count, &details); err != nil || count != 7 ||
		!strings.Contains(details, "metadata_sha256") || strings.Contains(details, "private-value") {
		t.Fatalf("incorrect audit count/metadata redaction: %d (%v)", count, err)
	}
}

func TestPostgresOperatorGuildAddCompetesAcrossHosts(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	first, second := announcementTestAPI(t, store), announcementTestAPI(t, peer)
	one := roomTestSession(t, ctx, store, Operator, "operator")
	two := roomTestSession(t, ctx, peer, Operator, "operator")
	left := roomTestSession(t, ctx, store, Player, "game")
	right := roomTestSession(t, ctx, peer, Player, "game")
	member := roomTestSession(t, ctx, store, Player, "game")
	each := []struct {
		store *Store
		host  *API
		actor Session
		owner Session
	}{
		{store, first, one, left},
		{peer, second, two, right},
	}
	data, err := json.Marshal(map[string]any{"revision": "1", "reason": "并发测试", "accounts": []string{member.ID}})
	if err != nil {
		t.Fatal(err)
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	start := make(chan struct{})
	for _, candidate := range each {
		guild, err := candidate.store.Guilds.Create(ctx, candidate.owner.ID, rand.Text(), false)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			<-start
			path := "/v1/admin/guilds/" + guild.ID + "/members"
			responses <- announcementTestRequest(ctx, candidate.host, candidate.actor.AccessToken, "POST", path, rand.Text(), data)
		}()
	}
	close(start)
	statuses := map[int]int{}
	for range 2 {
		recorder := <-responses
		if recorder.Code != 200 && recorder.Code != 409 {
			t.Fatalf("cross-guild operation returned %d: %s", recorder.Code, recorder.Body)
		}
		statuses[recorder.Code]++
	}
	if statuses[200] != 1 || statuses[409] != 1 {
		t.Fatalf("concurrent requests did not produce exactly one winner: %+v", statuses)
	}
}
