package backend

import (
	"crypto/rand"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

func TestPostgresGuildScopedBans(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	first, second := announcementTestAPI(t, store), announcementTestAPI(t, peer)
	player := func() Session { return roomTestSession(t, ctx, store, Player, "game") }
	owner, officer, fellow, member, applicant, outsider := player(), player(), player(), player(), player(), player()
	operator := roomTestSession(t, ctx, store, Operator, "operator")
	moderator := roomTestSession(t, ctx, store, Moderator, "operator")
	guild, err := store.Guilds.Create(ctx, owner.ID, rand.Text(), true)
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.Guilds.Create(ctx, outsider.ID, rand.Text(), true)
	if err != nil {
		t.Fatal(err)
	}
	for _, current := range []Session{officer, fellow, member} {
		if _, err := store.Guilds.Join(ctx, guild.ID, current.ID); err != nil {
			t.Fatal(err)
		}
	}
	for _, moderator := range []Session{officer, fellow} {
		if err := store.Guilds.EditMember(ctx, guild.ID, owner.ID, moderator.ID, "officer"); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Guilds.Invite(ctx, guild.ID, owner.ID, applicant.ID); err != nil {
		t.Fatal(err)
	}
	joinPath := func(group string) string { return "/v1/guilds/" + group + "/join" }
	path := "/v1/guilds/" + guild.ID + "/bans"
	adminPath := "/v1/admin/guilds/" + guild.ID + "/bans"
	applications := func(guild string) string { return "/v1/guilds/" + guild + "/applications" }
	send := func(host *API, actor Session, method, target, key string, body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		var data []byte
		if body != nil {
			var err error
			data, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		recorder := announcementTestRequest(ctx, host, actor.AccessToken, method, target, key, data)
		requireAnnouncementStatus(t, recorder, status)
		return recorder
	}
	send(first, applicant, "POST", applications(guild.ID), "", nil, 200)
	ban := func(duration int, accounts ...string) guilds.BanInput {
		return guilds.BanInput{AccountIDs: accounts, DurationSeconds: duration}
	}
	send(first, member, "GET", path, "", nil, 403)
	send(first, moderator, "GET", adminPath, "", nil, 403)
	send(second, officer, "POST", path, "", ban(600, member.ID, fellow.ID), 403)
	send(second, owner, "POST", path, "", ban(0, owner.ID), 403)
	send(second, owner, "POST", path, "", ban(guilds.MaxBanSeconds+1, applicant.ID), 400)
	if role, err := guilds.Role(ctx, peer.db, guild.ID, member.ID); err != nil || role != "member" {
		t.Fatalf("unauthorized batch partially removed a member: %q (%v)", role, err)
	}

	send(second, officer, "POST", path, "", ban(600, member.ID, applicant.ID), 204)
	var firstPage guilds.BanPage
	list := send(first, owner, "GET", path+"?limit=1", "", nil, 200)
	if err := json.Unmarshal(list.Body.Bytes(), &firstPage); err != nil || len(firstPage.Bans) != 1 || firstPage.NextCursor == "" {
		t.Fatalf("ban list did not page: %+v (%v)", firstPage, err)
	}
	banned := firstPage.Bans[0]
	if banned.ExpiresAt == nil || banned.ExpiresAt.Sub(banned.BannedAt) != 10*time.Minute {
		t.Fatalf("incorrect stored duration: %+v", banned)
	}
	cursor := "?limit=1&after=" + url.QueryEscape(firstPage.NextCursor)
	send(second, operator, "GET", "/v1/admin/guilds/"+other.ID+"/bans"+cursor, "", nil, 400)
	var pageTwo guilds.BanPage
	list = send(second, operator, "GET", adminPath+cursor, "", nil, 200)
	if err := json.Unmarshal(list.Body.Bytes(), &pageTwo); err != nil || len(pageTwo.Bans) != 1 ||
		pageTwo.Bans[0].AccountID == banned.AccountID || pageTwo.NextCursor != "" {
		t.Fatalf("ban list repeated an entry: %+v (%v)", pageTwo, err)
	}
	send(first, officer, "POST", path, "", ban(600, applicant.ID, member.ID), 204)
	list = send(first, owner, "GET", path+"?limit=1", "", nil, 200)
	var repeated guilds.BanPage
	if err := json.Unmarshal(list.Body.Bytes(), &repeated); err != nil || len(repeated.Bans) != 1 || repeated.Bans[0].ExpiresAt == nil ||
		!repeated.Bans[0].BannedAt.Equal(banned.BannedAt) || !repeated.Bans[0].ExpiresAt.Equal(*banned.ExpiresAt) {
		t.Fatalf("player retry extended an existing ban: %+v (%v)", repeated, err)
	}
	var state string
	var decided bool
	var invites int
	err = peer.db.QueryRowContext(ctx, `SELECT state, decided_at IS NOT NULL,
		(SELECT COUNT(*) FROM guild_invites WHERE guild_id = $1 AND account_id = $2)
		FROM guild_applications WHERE guild_id = $1 AND account_id = $2`, guild.ID, applicant.ID).Scan(&state, &decided, &invites)
	if err != nil || state != "rejected" || !decided || invites != 0 {
		t.Fatalf("ban left pending admission state: %s %t %d (%v)", state, decided, invites, err)
	}
	notes, err := peer.Notifications(ctx, member.ID, 0, false)
	if err != nil || len(notes) != 1 || notes[0].Kind != "guild_banned" {
		t.Fatalf("expected one durable ban notice: %+v (%v)", notes, err)
	}
	var notice struct {
		FormatVersion uint32 `json:"format_version"`
		Data          struct {
			GuildID   string    `json:"guild_id"`
			GuildName string    `json:"guild_name"`
			ExpiresAt time.Time `json:"expires_at"`
		} `json:"data"`
	}
	if err := json.Unmarshal(notes[0].Data, &notice); err != nil || notice.FormatVersion != 1 ||
		notice.Data.GuildID != guild.ID || notice.Data.GuildName != guild.Name || !notice.Data.ExpiresAt.Equal(*banned.ExpiresAt) {
		t.Fatalf("wrong ban notice envelope: %+v (%v)", notice, err)
	}
	send(second, member, "POST", joinPath(guild.ID), "", nil, 403)
	send(second, applicant, "POST", applications(guild.ID), "", nil, 403)
	send(first, owner, "POST", "/v1/guilds/"+guild.ID+"/invites", "", map[string]string{"account_id": applicant.ID}, 403)
	send(second, member, "POST", joinPath(other.ID), "", nil, 200)

	send(first, owner, "POST", path, "", ban(0, applicant.ID), 204)
	send(second, officer, "DELETE", path+"/"+applicant.ID, "", nil, 403)
	send(second, officer, "POST", path, "", ban(60, applicant.ID), 403)
	adminBan := map[string]any{"account_ids": []string{applicant.ID}, "reason": "核对公会禁入"}
	send(first, operator, "POST", adminPath, "", adminBan, 400)
	send(first, operator, "POST", adminPath, "apply", adminBan, 204)
	send(second, operator, "POST", adminPath, "apply", adminBan, 204)
	send(second, owner, "DELETE", path+"/"+applicant.ID, "", nil, 403)
	reason := map[string]string{"reason": "复核后撤销"}
	send(second, operator, "DELETE", adminPath+"/"+applicant.ID, "release", reason, 204)
	send(first, operator, "DELETE", adminPath+"/"+applicant.ID, "release", reason, 204)
	send(second, operator, "POST", adminPath, "apply", adminBan, 204)
	send(first, applicant, "POST", joinPath(guild.ID), "", nil, 200)
	send(first, owner, "DELETE", path+"/not-previously-banned", "", nil, 204)
	send(second, owner, "DELETE", path+"/not-previously-banned", "", nil, 204)

	if _, err := store.db.ExecContext(ctx, `UPDATE guild_bans SET banned_at = statement_timestamp() - interval '20 seconds',
		expires_at = statement_timestamp() - interval '10 seconds' WHERE guild_id = $1 AND account_id = $2`, guild.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	list = send(first, owner, "GET", path, "", nil, 200)
	var empty guilds.BanPage
	if err := json.Unmarshal(list.Body.Bytes(), &empty); err != nil || len(empty.Bans) != 0 {
		t.Fatalf("ban list included expired entries: %+v (%v)", empty, err)
	}
	if err := peer.Guilds.EditMember(ctx, other.ID, member.ID, member.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.Guilds.Join(ctx, guild.ID, member.ID); err != nil {
		t.Fatalf("expired ban still blocks admission: %v", err)
	}
	var audits int
	err = peer.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE target = $1 AND actor_id = $2
		AND action IN ('ban_guild_members', 'unban_guild_member')`, guild.ID, operator.ID).Scan(&audits)
	if err != nil || audits != 2 {
		t.Fatalf("expected two unique operator audit events: %d (%v)", audits, err)
	}
}
