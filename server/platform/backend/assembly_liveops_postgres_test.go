package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	configapp "github.com/kiroeko/astra-wanderer/server/platform/application/configs"
	inboxapp "github.com/kiroeko/astra-wanderer/server/platform/application/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	confighttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/configs"
	inboxhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/inbox"
	storagehttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/storage"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/configs"
	"github.com/kiroeko/astra-wanderer/server/platform/services/storage"
)

func TestPostgresStandaloneConfigurationInboxAndStorage(t *testing.T) {
	fixture := testPostgresStore(t)
	ctx, db := t.Context(), fixture.DB()
	player := roomTestSession(t, ctx, fixture, Player, "game")
	admin := roomTestSession(t, ctx, fixture, Admin, "operator")
	configurations := configs.New(db, nil)
	publication, err := configapp.NewPublication(db, configurations)
	if err != nil {
		t.Fatal(err)
	}
	moderation, err := inboxapp.NewModeration(db)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	players, operators := standalonePolicies(t, db, mux)
	if err := confighttp.RegisterPlayer(players, configurations); err != nil {
		t.Fatal(err)
	}
	if err := confighttp.RegisterOperator(operators, configurations, publication); err != nil {
		t.Fatal(err)
	}
	if err := inboxhttp.RegisterPlayer(players, inboxhttp.DirectPlayerUseCases(inbox.New(db))); err != nil {
		t.Fatal(err)
	}
	if err := inboxhttp.RegisterOperator(operators, moderation); err != nil {
		t.Fatal(err)
	}
	collection := storage.StorageCollection{Key: "assembly-" + rand.Text(), ClientWritable: true, Indexes: []storage.StorageIndex{
		{Name: "rank", Path: "rank", Kind: "number"},
	}}
	objects := storage.New(db)
	catalog, err := storage.DefineCollections([]storage.StorageCollection{collection})
	if err != nil {
		t.Fatal(err)
	}
	if err := objects.RegisterIndexes(ctx, collection); err != nil {
		t.Fatal(err)
	}
	if err := storagehttp.RegisterPlayer(players, &objects, catalog, storagehttp.PlayerOperations{}); err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(mux)
	defer host.Close()
	roomTestRequest(t, ctx, host, "GET", "/v1/configs", "", "", 401, nil)
	roomTestRequest(t, ctx, host, "GET", "/v1/admin/configs", player.AccessToken, "", 403, nil)
	roomTestRequest(t, ctx, host, "GET", "/v1/admin/runtime-settings", admin.AccessToken, "", 404, nil)
	roomTestRequest(t, ctx, host, "POST", "/v1/admin/notifications/online", admin.AccessToken, "{}", 405, nil)
	roomTestRequest(t, ctx, host, "GET", "/v1/rooms", player.AccessToken, "", 404, nil)
	key := "assembly-" + rand.Text()
	input := `{"key":"` + key + `","rollout_percent":100,"value":{"speed":3}}`
	var published, retry, resolved configs.Release
	requestKey := rand.Text()
	roomTestRequest(t, ctx, host, "POST", "/v1/admin/configs", admin.AccessToken, input, 200, &published, requestKey)
	roomTestRequest(t, ctx, host, "POST", "/v1/admin/configs", admin.AccessToken, input, 200, &retry, requestKey)
	roomTestRequest(t, ctx, host, "GET", "/v1/configs/"+key, player.AccessToken, "", 200, &resolved)
	if published.ID == "" || published.ID != retry.ID || published.ID != resolved.ID {
		t.Fatalf("published/replayed/resolved config IDs: %q %q %q", published.ID, retry.ID, resolved.ID)
	}
	collectionPath := "/v1/storage/" + collection.Key
	var object storage.StorageObject
	roomTestRequest(t, ctx, host, "PUT", collectionPath+"/runner", player.AccessToken, `{"value":{"rank":5}}`, 200, &object)
	var matches storage.Results
	roomTestRequest(t, ctx, host, "POST", collectionPath+"/query", player.AccessToken, `{"index":"rank","min":1}`, 200, &matches)
	if len(matches.Objects) != 1 || matches.Objects[0].Owner != player.ID || matches.Objects[0].Revision != object.Revision {
		t.Fatalf("indexed view did not match the committed object: %+v", matches)
	}
	id, _ := seedOperatorNotification(t, fixture, player.ID, "Independent inbox")
	var notices []inbox.Notification
	const playerInbox = "/v1/social/notifications"
	roomTestRequest(t, ctx, host, "GET", playerInbox, player.AccessToken, "", 200, &notices)
	if len(notices) != 1 {
		t.Fatalf("expected an inbox entry, got %+v", notices)
	}
	roomTestRequest(t, ctx, host, "POST", playerInbox+"/"+id+"/read", player.AccessToken, "", 204, nil)
	for range 2 {
		roomTestRequest(t, ctx, host, "DELETE", "/v1/admin/notifications/"+id, admin.AccessToken, `{"reason":"verify retry"}`, 204, nil)
	}
	for action, target := range map[string]string{"publish_config": key, "delete_notification": id} {
		var count int
		err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_log WHERE actor_id=$1 AND action=$2 AND target=$3 AND outcome='success'",
			admin.ID, action, target).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("expected a single %s audit, got %d: %v", action, count, err)
		}
	}
}

func standalonePolicies(t *testing.T, db *sql.DB, mux *http.ServeMux) (httpapi.Player, httpapi.Operator) {
	t.Helper()
	withSession := func(scope, permission string, handle httpapi.AccountEndpoint) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			actor, err := httpapi.AuthenticateBearer(r, func(ctx context.Context, token string) (Identity, error) {
				return identity.Authenticate(ctx, db, token)
			})
			if err == nil && actor.Scope != scope {
				err = identity.ErrForbidden
			}
			if err == nil && permission != "" {
				err = staff.Authorize(r.Context(), db, actor, permission)
			}
			if err == nil {
				err = handle(w, r, actor)
			}
			switch {
			case errors.Is(err, identity.ErrUnauthorized):
				w.WriteHeader(http.StatusUnauthorized)
			case errors.Is(err, identity.ErrForbidden):
				w.WriteHeader(http.StatusForbidden)
			case errors.Is(err, ErrNotFound):
				w.WriteHeader(http.StatusNotFound)
			case err != nil:
				t.Errorf("standalone request failed: %v", err)
				w.WriteHeader(http.StatusInternalServerError)
			}
		}
	}
	players := func(pattern string, handle httpapi.AccountEndpoint) {
		mux.Handle(pattern, withSession("game", "", handle))
	}
	operators := func(pattern, permission string, handle httpapi.AccountEndpoint) {
		mux.Handle(pattern, withSession("operator", permission, handle))
	}
	return players, operators
}
