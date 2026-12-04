package assembly

import (
	"net/http"
	"testing"

	guildapp "github.com/kiroeko/astra-wanderer/server/platform/application/guilds"
	guildhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/schema"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/deletion"
)

func TestPostgresGuildsFromEmptyDatabase(t *testing.T) {
	ctx, db := emptyDB(t, "ASTRA_GUILDS_TEST_POSTGRES_DSN")
	if err := schema.Install(ctx, db, identity.SchemaV1(), guilds.SchemaV1()); err == nil {
		t.Fatal("installed guilds without the display-name collation component")
	}
	checkTables(t, ctx, db)
	installTwice(t, ctx, db, identity.SchemaV1(), deletion.SchemaV1(), schema.PrimitivesV1(), guilds.SchemaV1())
	checkTables(t, ctx, db, "accounts", "auth_sessions", "operator_acl_templates", "account_deletions", "platform_schema_components",
		"guilds", "guild_members", "guild_invites", "guild_applications", "guild_bans")
	repository := guilds.New(db, guilds.Effects{})
	commands, err := guildapp.New(db)
	if err != nil {
		t.Fatal(err)
	}
	passwords := credentials.NewPasswords()
	app := newRoutes(t, db, passwords)
	deleteAccounts := enableDeletion(t, app, db, passwords, deletion.Effects{Purge: repository.RetireAccountTx})
	if err := guildhttp.RegisterPlayer(app.player, &repository, commands, guildhttp.PlayerOperations{}); err != nil {
		t.Fatal(err)
	}
	client := newClient(t, ctx, app.mux)
	owner, member := client.login(t, "owner"), client.login(t, "member")
	var team guilds.Guild
	client.request(t, http.MethodPost, "/v1/guilds", owner.AccessToken, `{"name":"Independent Guild","open":false}`, http.StatusOK, &team)
	path := "/v1/guilds/" + team.ID
	client.request(t, http.MethodPost, path+"/invites", owner.AccessToken, `{"account_id":"`+member.ID+`"}`, http.StatusNoContent, nil)
	client.request(t, http.MethodPost, path+"/join", member.AccessToken, "", http.StatusOK, nil)
	client.request(t, http.MethodGet, "/v1/social/notifications", member.AccessToken, "", http.StatusNotFound, nil)
	client.deleteAccount(t, db, deleteAccounts, owner)
	var updated struct {
		Guild *guilds.Guild `json:"guild"`
	}
	client.request(t, http.MethodGet, "/v1/guilds/current", member.AccessToken, "", http.StatusOK, &updated)
	if updated.Guild == nil || updated.Guild.ID != team.ID || updated.Guild.Owner != member.ID || updated.Guild.Size != 1 {
		t.Fatalf("account cleanup did not transfer ownership: %+v", updated.Guild)
	}
}
