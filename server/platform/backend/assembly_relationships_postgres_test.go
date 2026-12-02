package backend

import (
	"net/http"
	"net/http/httptest"
	"testing"

	relationshipapp "github.com/kiroeko/astra-wanderer/server/platform/application/relationships"
	relationshiphttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/relationships"
)

func TestPostgresStandaloneRelationships(t *testing.T) {
	fixture := testPostgresStore(t)
	ctx, db := t.Context(), fixture.DB()
	first := roomTestSession(t, ctx, fixture, Player, "game")
	second := roomTestSession(t, ctx, fixture, Player, "game")
	social, err := relationshipapp.New(db, relationshipapp.Effects{})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	player, _ := standalonePolicies(t, db, mux)
	if err := relationshiphttp.RegisterPlayer(player, social, relationshiphttp.PlayerOperations{}, true); err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(mux)
	defer host.Close()
	const friends = "/v1/social/friends"
	roomTestRequest(t, ctx, host, "POST", friends+"/"+second.ID+"/request", first.AccessToken, "", 204, nil)
	roomTestRequest(t, ctx, host, "POST", friends+"/"+first.ID+"/accept", second.AccessToken, "", 204, nil)
	var list []PublicAccount
	roomTestRequest(t, ctx, host, "GET", friends, first.AccessToken, "", 200, &list)
	if len(list) != 1 || list[0].ID != second.ID {
		t.Fatalf("expected accepted relationship, got %+v", list)
	}
	roomTestRequest(t, ctx, host, "GET", friends+"/"+second.ID+"/characters", first.AccessToken, "", 404, nil)
	roomTestRequest(t, ctx, host, "GET", "/v1/social/notifications", first.AccessToken, "", 404, nil)
	roomTestRequest(t, ctx, host, "GET", "/v1/chat/global/general", first.AccessToken, "", 404, nil)
	var notifications int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM notifications WHERE account_id IN ($1,$2)", first.ID, second.ID).Scan(&notifications); err != nil ||
		notifications != 0 {
		t.Fatalf("unexpected inbox integration: count=%d, err=%v", notifications, err)
	}
}
