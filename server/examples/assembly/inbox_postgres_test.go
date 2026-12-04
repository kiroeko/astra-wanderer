package assembly

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"
	"testing"

	inboxhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/schema"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/deletion"
	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/announcements"
	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/topics"
)

func TestPostgresInboxFromEmptyDatabase(t *testing.T) {
	ctx, db := emptyDB(t, "ASTRA_INBOX_TEST_POSTGRES_DSN")
	if err := schema.Install(ctx, db, identity.SchemaV1(), inbox.SchemaV1()); err == nil {
		t.Fatal("installed inbox without its durable topic dependency")
	}
	checkTables(t, ctx, db)
	components := []schema.Component{identity.SchemaV1(), deletion.SchemaV1(), topics.SchemaV1(), inbox.SchemaV1()}
	installTwice(t, ctx, db, components...)
	checkTables(t, ctx, db, "accounts", "auth_sessions", "operator_acl_templates", "account_deletions", "platform_schema_components",
		"live_topics", "notifications", "business_notification_batches")
	box := inbox.New(db)
	passwords := credentials.NewPasswords()
	app := newRoutes(t, db, passwords)
	deleteAccounts := enableDeletion(t, app, db, passwords, deletion.Effects{Purge: func(ctx context.Context, tx *sql.Tx, account string) error {
		return inbox.RetireAccountTx(ctx, tx, account, nil)
	}})
	if err := inboxhttp.RegisterPlayer(app.player, inboxhttp.DirectPlayerUseCases(box)); err != nil {
		t.Fatal(err)
	}
	client := newClient(t, ctx, app.mux)
	sender, recipient := client.login(t, "sender"), client.login(t, "recipient")
	batch := []inbox.Delivery{
		{AccountID: sender.ID, Key: "own", Kind: "reward", Data: []byte(`{"amount":1}`)},
		{AccountID: recipient.ID, Key: "keep", Kind: "reward", Data: []byte(`{"amount":2}`)},
		{AccountID: recipient.ID, Key: "social", Kind: "direct_message", Data: []byte(`{"account_id":"` + sender.ID + `"}`)},
	}
	for range 2 {
		count, err := box.SendBatch(ctx, "example", "welcome", batch)
		if err != nil || count != len(batch) {
			t.Fatalf("unexpected batch delivery: %d (%v)", count, err)
		}
	}
	const notices = "/v1/social/notifications"
	var visible []inbox.Notification
	client.request(t, http.MethodGet, notices, recipient.AccessToken, "", http.StatusOK, &visible)
	if len(visible) != 2 {
		t.Fatalf("expected exactly two notices, got %+v", visible)
	}
	client.request(t, http.MethodPost, notices+"/"+strconv.FormatUint(visible[0].ID, 10)+"/read", recipient.AccessToken, "", http.StatusNoContent, nil)
	client.deleteAccount(t, db, deleteAccounts, sender)
	client.request(t, http.MethodGet, notices, recipient.AccessToken, "", http.StatusOK, &visible)
	if len(visible) != 1 || visible[0].Kind != "reward" {
		t.Fatalf("account removal changed unrelated inbox data: %+v", visible)
	}
	checkCount(t, ctx, db, 0, "SELECT count(*) FROM live_topics WHERE topic = $1", inbox.Topic(sender.ID))

	// Install the optional announcement producer only after testing inbox cleanup.
	installTwice(t, ctx, db, append(components, announcements.SchemaV1())...)
	_, err := postgres.InTx(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		_, _, err := announcements.Publish(ctx, tx, recipient.ID, "bulletin", announcements.Request{
			Audience: "account", AccountID: recipient.ID, Title: "Bulletin", Body: "A new route is open",
		})
		return struct{}{}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	deliver := func() (bool, error) {
		return postgres.InTx(ctx, db, func(tx *sql.Tx) (bool, error) {
			return announcements.DeliverBatch(ctx, tx, inbox.Topic(""))
		})
	}
	if delivered, err := deliver(); err != nil || !delivered {
		t.Fatalf("announcement worker did not deliver: %t (%v)", delivered, err)
	}
	if delivered, err := deliver(); err != nil || delivered {
		t.Fatalf("announcement did not finish exactly once: %t (%v)", delivered, err)
	}
	checkCount(t, ctx, db, 1, "SELECT count(*) FROM notifications WHERE account_id = $1 AND kind = 'announcement'", recipient.ID)
}
