package assembly

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/sessions"
	storagehttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/storage"
	"github.com/kiroeko/astra-wanderer/server/platform/schema"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/deletion"
	"github.com/kiroeko/astra-wanderer/server/platform/services/storage"
)

func TestPostgresAccountsAndStorageFromEmptyDatabase(t *testing.T) {
	ctx, db := emptyDB(t, "ASTRA_STORAGE_TEST_POSTGRES_DSN")
	probe := schema.Component{Name: "install_probe", DDL: "CREATE TABLE install_probe (id INTEGER PRIMARY KEY)"}
	if err := schema.Install(ctx, db, probe, storage.SchemaV1()); err == nil || !strings.Contains(err.Error(), "accounts_sessions") {
		t.Fatalf("storage installation without accounts returned %v", err)
	}
	checkTables(t, ctx, db)

	components := []schema.Component{identity.SchemaV1(), deletion.SchemaV1(), storage.SchemaV1()}
	installTwice(t, ctx, db, components...)
	checkTables(t, ctx, db, "accounts", "auth_sessions", "operator_acl_templates", "account_deletions", "platform_schema_components",
		"storage_objects", "storage_index_scopes", "storage_index_definitions", "storage_index_values")
	if err := schema.CheckSelection(ctx, db, components[:2]...); err == nil || !strings.Contains(err.Error(), "storage") {
		t.Fatalf("deletion assembly omitted an installed component: %v", err)
	}

	store := storage.New(db)
	passwords := credentials.NewPasswords()
	deletions := deletion.New(db, passwords, deletion.Effects{})
	app := newRoutes(t, db, passwords)
	if err := sessions.RegisterDeletion(app.public, app.player, deletions, nil); err != nil {
		t.Fatal(err)
	}
	collection := storage.StorageCollection{Key: "profile", ClientWritable: true, Indexes: []storage.StorageIndex{
		{Name: "rank", Path: "rank", Kind: "number"},
	}}
	catalog, err := storage.DefineCollections([]storage.StorageCollection{collection})
	if err != nil {
		t.Fatal(err)
	}
	if err := storagehttp.RegisterPlayer(app.player, &store, catalog, storagehttp.PlayerOperations{}); err != nil {
		t.Fatal(err)
	}
	client := newClient(t, ctx, app.mux)
	leaving, staying := client.login(t, "leaving"), client.login(t, "staying")
	const profile = "/v1/storage/profile"
	var original storage.StorageObject
	client.request(t, http.MethodPut, profile+"/runner", leaving.AccessToken, `{"value":{"rank":5}}`, http.StatusOK, &original)
	client.request(t, http.MethodGet, profile+"/runner", leaving.AccessToken, "", http.StatusOK, nil)
	for range 2 {
		if err := store.RegisterIndexes(ctx, collection); err != nil {
			t.Fatal(err)
		}
	}
	var results storage.Results
	client.request(t, http.MethodPost, profile+"/query", leaving.AccessToken, `{"index":"rank","value":5}`, http.StatusOK, &results)
	if len(results.Objects) != 1 || results.Objects[0].Revision != original.Revision {
		t.Fatalf("backfill did not return the original storage revision: %+v", results)
	}
	client.request(t, http.MethodPut, profile+"/runner", staying.AccessToken, `{"value":{"rank":8}}`, http.StatusOK, nil)

	key, digest := credentials.NewToken()
	const receipt = "/v1/account-deletions/current"
	request := `{"confirm_account_id":"` + leaving.ID + `","deletion_key":"` + key + `","password":"`
	client.request(t, http.MethodDelete, "/v1/accounts/me", leaving.AccessToken, request+`wrong"}`, http.StatusForbidden, nil)
	client.request(t, http.MethodGet, receipt, key, "", http.StatusNotFound, nil)
	var status deletion.Status
	client.request(t, http.MethodDelete, "/v1/accounts/me", leaving.AccessToken, request+testPassword+`"}`, http.StatusAccepted, &status)
	if status.State != "cooldown" || status.RequestedAt.IsZero() {
		t.Fatalf("unexpected deletion request: %+v", status)
	}
	client.request(t, http.MethodGet, profile+"/runner", leaving.AccessToken, "", http.StatusUnauthorized, nil)
	client.request(t, http.MethodGet, "/v1/rooms", staying.AccessToken, "", http.StatusNotFound, nil)

	if _, err := db.ExecContext(ctx, `UPDATE account_deletions SET purge_after = statement_timestamp(),
		cancel_until = statement_timestamp() WHERE account_id = $1`, leaving.ID); err != nil {
		t.Fatal(err)
	}
	work, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		deletions.Run(work, slog.Default())
	}()
	defer func() {
		stop()
		<-done
	}()
	poll := time.NewTicker(25 * time.Millisecond)
	defer poll.Stop()
	for status.State != "complete" {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-poll.C:
			client.request(t, http.MethodGet, receipt, key, "", http.StatusOK, &status)
		}
	}
	var leftovers int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM accounts WHERE id = $1)
		+ (SELECT count(*) FROM auth_sessions WHERE account_id = $1)
		+ (SELECT count(*) FROM storage_objects WHERE owner_id = $1)
		+ (SELECT count(*) FROM storage_index_values WHERE owner_id = $1)`, leaving.ID).Scan(&leftovers); err != nil || leftovers != 0 {
		t.Fatalf("deleted account has %d remaining records: %v", leftovers, err)
	}
	client.request(t, http.MethodPost, profile+"/query", staying.AccessToken, `{"index":"rank","value":8}`, http.StatusOK, &results)
	if len(results.Objects) != 1 || results.Objects[0].Owner != staying.ID {
		t.Fatal("cleanup affected another account's storage")
	}
	if _, err := db.ExecContext(ctx, `UPDATE account_deletions SET completed_at = statement_timestamp() - INTERVAL '31 days' WHERE request_hash = $1`, digest[:]); err != nil {
		t.Fatal(err)
	}
	if err := deletions.PruneReceipts(ctx); err != nil {
		t.Fatal(err)
	}
	var receiptPresent bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM account_deletions WHERE request_hash = $1)", digest[:]).
		Scan(&receiptPresent); err != nil || receiptPresent {
		t.Fatalf("expired deletion receipt still stored: %t (%v)", receiptPresent, err)
	}
	client.request(t, http.MethodGet, receipt, key, "", http.StatusNotFound, nil)
}
