package backend

import (
	"crypto/rand"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	guildhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

func TestPostgresOperatorGuildDirectory(t *testing.T) {
	ctx := t.Context()
	store, peer := testPostgresStore(t), testPostgresStore(t)
	first, second := operatorTestHost(t, store, nil), operatorTestHost(t, peer, nil)
	owner := roomTestSession(t, ctx, store, Player, "game")
	otherOwner := roomTestSession(t, ctx, store, Player, "game")
	member := roomTestSession(t, ctx, store, Player, "game")
	nonmember := roomTestSession(t, ctx, store, Player, "game")
	moderator := roomTestSession(t, ctx, store, Moderator, "operator")
	operator := roomTestSession(t, ctx, store, Operator, "operator")
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	tag := rand.Text()[:8]
	closed, err := store.Guilds.Create(ctx, owner.ID, "Équipe% "+tag, false)
	if err != nil {
		t.Fatal(err)
	}
	open, err := peer.Guilds.Create(ctx, otherOwner.ID, "Équipe "+tag, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Guilds.Invite(ctx, closed.ID, owner.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.Guilds.Join(ctx, closed.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	if err := peer.Guilds.EditMember(ctx, closed.ID, owner.ID, member.ID, "officer"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE guilds SET description = 'private directory listing', language = 'fr',
		avatar_url = 'https://example.test/guild.png', metadata = '{"tier":2}', max_members = 8,
		revision = 9007199254740993 WHERE id = $1`, closed.ID); err != nil {
		t.Fatal(err)
	}
	get := func(host *httptest.Server, session Session, path string, query url.Values, status int, out any) {
		t.Helper()
		if len(query) > 0 {
			path += "?" + query.Encode()
		}
		roomTestRequest(t, ctx, host, "GET", path, session.AccessToken, "", status, out)
	}
	const directory = "/v1/admin/guilds"
	const accounts = "/v1/admin/accounts/"
	get(first, moderator, directory, nil, 403, nil)
	get(second, owner, directory, nil, 403, nil)
	closedPath := directory + "/" + closed.ID
	openPath := directory + "/" + open.ID
	query := url.Values{"search": {"éQUIPE"}, "limit": {"1"}}
	var page guilds.OperatorDirectory
	get(first, operator, directory, query, 200, &page)
	wantIDs := []string{closed.ID, open.ID}
	slices.Sort(wantIDs)
	if len(page.Guilds) != 1 || page.Guilds[0].ID != wantIDs[0] || page.NextCursor == "" {
		t.Fatalf("wrong first directory page: %+v", page)
	}
	query.Set("after", page.NextCursor)
	page = guilds.OperatorDirectory{}
	get(second, operator, directory, query, 200, &page)
	if len(page.Guilds) != 1 || page.Guilds[0].ID != wantIDs[1] || page.NextCursor != "" {
		t.Fatalf("wrong last directory page: %+v", page)
	}
	query.Set("search", open.ID)
	get(second, operator, directory, query, 400, nil)
	for _, search := range []string{closed.ID, "% " + tag} {
		page = guilds.OperatorDirectory{}
		get(second, operator, directory, url.Values{"search": {search}}, 200, &page)
		if len(page.Guilds) != 1 || page.Guilds[0].ID != closed.ID || page.Guilds[0].Open {
			t.Fatalf("literal or exact search failed for %q: %+v", search, page)
		}
	}
	for _, invalid := range []url.Values{
		{"limit": {"101"}}, {"search": {"a", "b"}}, {"after": {strings.Repeat("a", 130)}},
		{"after": {"not-a-cursor"}}, {"search": {"contains\x00null"}},
	} {
		get(second, operator, directory, invalid, 400, nil)
	}
	var summary guilds.OperatorGuild
	get(second, operator, closedPath, nil, 200, &summary)
	if summary.Owner != owner.ID || summary.Size != 2 || summary.MaxMembers != 8 || summary.CreatedAt.IsZero() ||
		summary.Revision != "9007199254740993" || summary.Description != "private directory listing" || summary.Language != "fr" ||
		summary.AvatarURL != "https://example.test/guild.png" || !json.Valid(summary.Metadata) {
		t.Fatalf("guild details missing profile fields: %+v", summary)
	}
	get(second, operator, directory+"/"+rand.Text(), nil, 404, nil)
	var roster guilds.OperatorRoster
	get(first, operator, closedPath+"/members", url.Values{"limit": {"1"}}, 200, &roster)
	wantMembers := []string{owner.ID, member.ID}
	slices.Sort(wantMembers)
	if len(roster.Members) != 1 || roster.Members[0].Account != wantMembers[0] || roster.NextCursor == "" {
		t.Fatalf("wrong first roster page: %+v", roster)
	}
	query = url.Values{"limit": {"1"}, "after": {roster.NextCursor}}
	get(first, operator, openPath+"/members", query, 400, nil)
	roster = guilds.OperatorRoster{}
	get(second, operator, closedPath+"/members", query, 200, &roster)
	if len(roster.Members) != 1 || roster.Members[0].Account != wantMembers[1] || roster.Members[0].JoinedAt.IsZero() || roster.NextCursor != "" {
		t.Fatalf("wrong next roster page: %+v", roster)
	}
	var membership guilds.AccountGuild
	get(first, operator, accounts+member.ID+"/guild", nil, 200, &membership)
	if membership.Guild == nil || membership.Guild.ID != closed.ID || membership.Member == nil ||
		membership.Member.Account != member.ID || membership.Member.Role != "officer" {
		t.Fatalf("wrong account membership: %+v", membership)
	}
	get(second, operator, accounts+nonmember.ID+"/guild", nil, 200, &membership)
	if membership.Guild != nil || membership.Member != nil {
		t.Fatalf("nonmember has guild data: %+v", membership)
	}
	get(first, operator, accounts+rand.Text()+"/guild", nil, 404, nil)
	get(first, operator, closedPath+"/export", nil, 403, nil)
	var exportedJSON json.RawMessage
	get(second, admin, closedPath+"/export", nil, 200, &exportedJSON)
	var exported guildhttp.OperatorGuildExport
	if err := json.Unmarshal(exportedJSON, &exported); err != nil {
		t.Fatal(err)
	}
	if exported.FormatVersion != 1 || exported.Guild.ID != closed.ID || exported.Guild.Revision != summary.Revision ||
		len(exported.Members) != exported.Guild.Size || exported.Members[0].Account != wantMembers[0] ||
		exported.Members[1].Account != wantMembers[1] || strings.Contains(string(exportedJSON), "email") || strings.Contains(string(exportedJSON), "password") {
		t.Fatalf("wrong or unredacted export: %s", exportedJSON)
	}
}
