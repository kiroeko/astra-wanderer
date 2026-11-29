package backend

import (
	"crypto/rand"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

func TestPostgresOperatorGuildApplications(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	first, second := announcementTestAPI(t, store), announcementTestAPI(t, peer)
	operator := roomTestSession(t, ctx, store, Operator, "operator")
	moderator := roomTestSession(t, ctx, store, Moderator, "operator")
	owner := roomTestSession(t, ctx, store, Player, "game")
	otherOwner := roomTestSession(t, ctx, store, Player, "game")
	applicant := roomTestSession(t, ctx, store, Player, "game")
	banned := roomTestSession(t, ctx, store, Player, "game")
	guild, err := store.Guilds.Create(ctx, owner.ID, rand.Text(), false)
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.Guilds.Create(ctx, otherOwner.ID, rand.Text(), false)
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/admin/guilds/" + guild.ID + "/applications"
	otherPath := "/v1/admin/guilds/" + other.ID + "/applications"
	send := func(host *API, token, method, path, key string, body map[string]string, status int) *httptest.ResponseRecorder {
		t.Helper()
		var data []byte
		if body != nil {
			data, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		recorder := announcementTestRequest(ctx, host, token, method, path, key, data)
		requireAnnouncementStatus(t, recorder, status)
		return recorder
	}
	const reason = "核对公会申请"
	submission := map[string]string{"account_id": applicant.ID, "reason": reason}
	send(first, moderator.AccessToken, "GET", path, "", nil, 403)
	send(first, moderator.AccessToken, "POST", path, "submit", submission, 403)
	send(first, applicant.AccessToken, "GET", path, "", nil, 403)
	send(first, operator.AccessToken, "POST", path, "", submission, 400)
	pendingResult := send(first, operator.AccessToken, "POST", path, "submit", submission, 200)
	var pending guilds.Application
	if err := json.Unmarshal(pendingResult.Body.Bytes(), &pending); err != nil || pending.ID == "" ||
		pending.GuildID != guild.ID || pending.AccountID != applicant.ID || pending.State != "pending" {
		t.Fatalf("invalid application %+v (%v)", pending, err)
	}
	replay := send(second, operator.AccessToken, "POST", path, "submit", submission, 200)
	if replay.Body.String() != pendingResult.Body.String() {
		t.Fatalf("submission did not replay on the second host: %s", replay.Body)
	}
	send(second, operator.AccessToken, "POST", path, "submit", map[string]string{"account_id": banned.ID, "reason": reason}, 409)
	anotherResult := send(second, operator.AccessToken, "POST", path, "submit-banned",
		map[string]string{"account_id": banned.ID, "reason": reason}, 200)
	var another guilds.Application
	if err := json.Unmarshal(anotherResult.Body.Bytes(), &another); err != nil || another.ID == "" || another.AccountID != banned.ID {
		t.Fatalf("invalid second application %+v (%v)", another, err)
	}
	firstPage := send(second, operator.AccessToken, "GET", path+"?limit=1", "", nil, 200)
	var page guilds.ApplicationPage
	if err := json.Unmarshal(firstPage.Body.Bytes(), &page); err != nil || len(page.Applications) != 1 || page.NextCursor == "" {
		t.Fatalf("expected page of one with cursor: %+v (%v)", page, err)
	}
	query := "?limit=1&after=" + url.QueryEscape(page.NextCursor)
	send(second, operator.AccessToken, "GET", otherPath+query, "", nil, 400)
	secondPage := send(first, operator.AccessToken, "GET", path+query, "", nil, 200)
	var rest guilds.ApplicationPage
	if err := json.Unmarshal(secondPage.Body.Bytes(), &rest); err != nil || len(rest.Applications) != 1 ||
		rest.NextCursor != "" || rest.Applications[0].ID == page.Applications[0].ID {
		t.Fatalf("expected a distinct application on second page: %+v (%v)", rest, err)
	}

	approval := map[string]string{"decision": "approve", "reason": reason}
	rejection := map[string]string{"decision": "reject", "reason": reason}
	send(first, operator.AccessToken, "PATCH", otherPath+"/"+pending.ID, "wrong-guild", approval, 404)
	send(first, operator.AccessToken, "PATCH", path+"/"+pending.ID, "approve", approval, 204)
	send(second, operator.AccessToken, "PATCH", path+"/"+pending.ID, "approve", approval, 204)
	send(second, operator.AccessToken, "PATCH", path+"/"+pending.ID, "approve", rejection, 409)
	if role, err := guilds.Role(ctx, peer.db, guild.ID, applicant.ID); err != nil || role != "member" {
		t.Fatalf("approved applicant did not become a member on second host: %s (%v)", role, err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE accounts SET banned_until = statement_timestamp() + interval '1 day' WHERE id = $1`, banned.ID); err != nil {
		t.Fatal(err)
	}
	send(second, operator.AccessToken, "PATCH", path+"/"+another.ID, "blocked-approval", approval, 403)
	send(second, operator.AccessToken, "PATCH", path+"/"+another.ID, "reject", rejection, 204)
	send(first, operator.AccessToken, "PATCH", path+"/"+another.ID, "reject", rejection, 204)
	final := send(first, operator.AccessToken, "GET", path, "", nil, 200)
	var empty guilds.ApplicationPage
	if err := json.Unmarshal(final.Body.Bytes(), &empty); err != nil || len(empty.Applications) != 0 {
		t.Fatalf("resolved applications remain in the pending queue: %+v (%v)", empty, err)
	}
	send(first, owner.AccessToken, "DELETE", "/v1/guilds/"+guild.ID, "", nil, 204)
	send(second, operator.AccessToken, "GET", path, "", nil, 404)
	send(second, operator.AccessToken, "PATCH", path+"/"+pending.ID, "approve", approval, 204)
	afterDisband := send(second, operator.AccessToken, "POST", path, "submit", submission, 200)
	if afterDisband.Body.String() != pendingResult.Body.String() {
		t.Fatal("original submission receipt was lost when the guild was disbanded")
	}
	var audits int
	err = peer.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE target = $1
		AND action IN ('submit_guild_application', 'decide_guild_application') AND actor_id = $2`, guild.ID, operator.ID).Scan(&audits)
	if err != nil || audits != 4 {
		t.Fatalf("expected four unique audited writes: %d (%v)", audits, err)
	}
}
