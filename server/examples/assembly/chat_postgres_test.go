package assembly

import (
	"context"
	"crypto/rand"
	"database/sql"
	"net/http"
	"testing"

	chatapp "github.com/kiroeko/astra-wanderer/server/platform/application/chat"
	relationshipapp "github.com/kiroeko/astra-wanderer/server/platform/application/relationships"
	chathttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/chat"
	relationshiphttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/relationships"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/chat"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/relationships"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/deletion"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/topics"
)

func TestPostgresChatAndRelationshipsFromEmptyDatabase(t *testing.T) {
	ctx, db := emptyDB(t, "ASTRA_CHAT_TEST_POSTGRES_DSN")
	installTwice(t, ctx, db, identity.SchemaV1(), deletion.SchemaV1(), staff.SchemaV1(), topics.SchemaV1(),
		relationships.SchemaV1(), chat.SchemaV1(), chat.ModerationSchemaV1())
	checkTables(t, ctx, db, "accounts", "auth_sessions", "operator_acl_templates", "account_deletions", "platform_schema_components",
		"audit_log", "operator_factors", "operator_password_resets", "operator_mutation_receipts",
		"friend_requests", "friendships", "account_blocks", "live_topics", "chat_messages", "chat_channel_presence",
		"chat_live_deliveries", "chat_temporary_receipts", "operator_chat_removal_receipts")
	repository, err := chat.New(db, chat.Effects{JoinedDelivery: true})
	if err != nil {
		t.Fatal(err)
	}
	social, err := relationshipapp.New(db, relationshipapp.Effects{})
	if err != nil {
		t.Fatal(err)
	}
	moderation, err := chatapp.NewModeration(db)
	if err != nil {
		t.Fatal(err)
	}
	passwords := credentials.NewPasswords()
	app := newRoutes(t, db, passwords)
	deleteAccounts := enableDeletion(t, app, db, passwords, deletion.Effects{Purge: func(ctx context.Context, tx *sql.Tx, account string) error {
		if err := chat.RetireAccountTx(ctx, tx, account); err != nil {
			return err
		}
		return relationships.RetireAccountTx(ctx, tx, account)
	}})
	if err := chathttp.RegisterPlayer(app.player, repository, chathttp.ChannelAccess{}, chathttp.PlayerOperations{}); err != nil {
		t.Fatal(err)
	}
	if err := chathttp.RegisterOperator(app.operator, moderation); err != nil {
		t.Fatal(err)
	}
	if err := relationshiphttp.RegisterPlayer(app.player, social, relationshiphttp.PlayerOperations{}, true); err != nil {
		t.Fatal(err)
	}
	client := newClient(t, ctx, app.mux)
	first, second := client.login(t, "sender"), client.login(t, "listener")
	admin := operatorSession(t, ctx, db, passwords)
	client.request(t, http.MethodGet, "/v1/admin/chat", admin.AccessToken, "", http.StatusOK, nil)
	client.request(t, http.MethodGet, "/v1/chat/room/arena", first.AccessToken, "", http.StatusNotFound, nil)
	client.request(t, http.MethodGet, "/v1/chat/guild/guild", first.AccessToken, "", http.StatusNotFound, nil)
	client.request(t, http.MethodGet, "/v1/chat/party/party", first.AccessToken, "", http.StatusNotFound, nil)
	const friends = "/v1/social/friends/"
	client.request(t, http.MethodPost, friends+second.ID+"/request", first.AccessToken, "", http.StatusNoContent, nil)
	client.request(t, http.MethodPost, friends+first.ID+"/accept", second.AccessToken, "", http.StatusNoContent, nil)
	const world = "/v1/chat/world/global"
	presence := rand.Text()
	if _, err := db.ExecContext(ctx, `INSERT INTO chat_channel_presence (channel_scope, channel_key, session_id,
		presence_id, owner_id, access_hash, binding, character_id, hidden, delivery, expires_at)
		SELECT 'world', 'global', id, $2, $3, access_hash, '', '', FALSE, 'persistent', statement_timestamp() + INTERVAL '1 minute'
		FROM auth_sessions WHERE id = $1`, second.SessionID, presence, rand.Text()); err != nil {
		t.Fatal(err)
	}
	var sent, retry chat.Message
	client.request(t, http.MethodPost, world, first.AccessToken, `{"body":"Hello world"}`, http.StatusOK, &sent, "hello-world")
	client.request(t, http.MethodPost, world, first.AccessToken, `{"body":"Hello world"}`, http.StatusOK, &retry, "hello-world")
	if sent.ID == 0 || retry.ID != sent.ID {
		t.Fatal("chat retry produced a different message")
	}
	checkCount(t, ctx, db, 1, "SELECT count(*) FROM chat_live_deliveries WHERE scope = 'world' AND channel_key = 'global'")
	client.request(t, http.MethodPost, "/v1/chat/direct/"+second.ID, first.AccessToken, `{"body":"Hello friend"}`, http.StatusOK, nil, "hello-friend")
	var history chat.Page
	client.request(t, http.MethodGet, "/v1/chat/direct/"+first.ID, second.AccessToken, "", http.StatusOK, &history)
	if len(history.Messages) != 1 || history.Messages[0].Body != "Hello friend" {
		t.Fatalf("unexpected direct history: %+v", history)
	}
	if _, err := db.ExecContext(ctx, `UPDATE chat_channel_presence SET expires_at = statement_timestamp() WHERE presence_id = $1`, presence); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE chat_live_deliveries SET expires_at = statement_timestamp()`); err != nil {
		t.Fatal(err)
	}
	if err := repository.PrunePresence(ctx); err != nil {
		t.Fatal(err)
	}
	if err := repository.PruneDeliveries(ctx); err != nil {
		t.Fatal(err)
	}
	checkCount(t, ctx, db, 0, "SELECT (SELECT count(*) FROM chat_channel_presence) + (SELECT count(*) FROM chat_live_deliveries)")
	client.deleteAccount(t, db, deleteAccounts, first)
	checkCount(t, ctx, db, 0, "SELECT (SELECT count(*) FROM chat_messages) + (SELECT count(*) FROM friendships)")
}
