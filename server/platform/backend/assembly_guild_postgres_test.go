package backend

import (
	"net/http"
	"net/http/httptest"
	"testing"

	guildapp "github.com/kiroeko/astra-wanderer/server/platform/application/guilds"
	guildhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

func TestPostgresStandaloneGuilds(t *testing.T) {
	fixture := testPostgresStore(t)
	ctx, db := t.Context(), fixture.DB()
	leader := roomTestSession(t, ctx, fixture, Player, "game")
	invitee := roomTestSession(t, ctx, fixture, Player, "game")
	admin := roomTestSession(t, ctx, fixture, Admin, "operator")
	repository := guilds.New(db, guilds.Effects{})
	commands, err := guildapp.New(db)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	players, operators := standalonePolicies(t, db, mux)
	if err := guildhttp.RegisterPlayer(players, &repository, commands, guildhttp.PlayerOperations{}); err != nil {
		t.Fatal(err)
	}
	if err := guildhttp.RegisterOperator(operators, &repository, commands); err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(mux)
	defer host.Close()
	var guild guilds.Guild
	roomTestRequest(t, ctx, host, "POST", "/v1/guilds", leader.AccessToken, `{"name":"Independent Guild","open":false}`, 200, &guild)
	roomTestRequest(t, ctx, host, "POST", "/v1/guilds/"+guild.ID+"/invites", leader.AccessToken,
		`{"account_id":"`+invitee.ID+`"}`, 204, nil)
	var joined guilds.Guild
	roomTestRequest(t, ctx, host, "POST", "/v1/guilds/"+guild.ID+"/join", invitee.AccessToken, "", 200, &joined)
	if guild.ID == "" || joined.ID != guild.ID {
		t.Fatalf("invitee joined %q, want guild %q", joined.ID, guild.ID)
	}
	var notifications int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM notifications WHERE account_id=$1", invitee.ID).Scan(&notifications); err != nil || notifications != 0 {
		t.Fatalf("unexpected inbox integration: count=%d, err=%v", notifications, err)
	}
	roomTestRequest(t, ctx, host, "GET", "/v1/admin/guilds/"+guild.ID, leader.AccessToken, "", 403, nil)
	roomTestRequest(t, ctx, host, "GET", "/v1/admin/guilds/"+guild.ID, admin.AccessToken, "", 200, nil)
	roomTestRequest(t, ctx, host, "GET", "/v1/chat/global/general", invitee.AccessToken, "", 404, nil)
	roomTestRequest(t, ctx, host, "GET", "/v1/social/notifications", invitee.AccessToken, "", 404, nil)
	roomTestRequest(t, ctx, host, "GET", "/v1/rooms", invitee.AccessToken, "", 404, nil)
}
