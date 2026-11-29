package backend

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
)

func TestPostgresOperatorTournamentsDirectoryAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	_, _, left, right := roomTestHostsWithWorker(t, ctx, store)
	operator := roomTestSession(t, ctx, store, Operator, "operator")
	moderator := roomTestSession(t, ctx, store, Moderator, "operator")
	game := roomTestSession(t, ctx, store, Player, "game")
	mode := "directory-" + rand.Text()
	start := time.Now().UTC().Truncate(time.Microsecond).Add(time.Hour)
	var oldest, newest tournaments.Instance
	for index := range 54 {
		instance, err := store.tournamentAdmin.Create(ctx, operator.ID, tournaments.Schedule{
			Mode: mode, Name: fmt.Sprintf("Exploration %02d", index), StartsAt: start.Add(time.Duration(index) * time.Minute),
			EndsAt: start.Add(2 * time.Hour), RewardGold: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		if index == 0 {
			oldest = instance
		}
		newest = instance
	}
	const path = "/v1/admin/tournaments"
	filters := url.Values{"mode": {mode}, "name": {"exploration"}, "limit": {"50"}}
	var first, second tournaments.Directory
	roomTestRequest(t, ctx, left, http.MethodGet, path+"?"+filters.Encode(), operator.AccessToken, "", http.StatusOK, &first)
	if len(first.Tournaments) != 50 || first.Tournaments[0].ID != newest.ID || first.NextCursor == "" {
		t.Fatalf("expected bounded first page with continuation: %+v", first)
	}
	filters.Set("after", first.NextCursor)
	roomTestRequest(t, ctx, right, http.MethodGet, path+"?"+filters.Encode(), operator.AccessToken, "", http.StatusOK, &second)
	if len(second.Tournaments) != 4 || second.Tournaments[3].ID != oldest.ID || second.NextCursor != "" {
		t.Fatalf("expected oldest events on second host: %+v", second)
	}
	filters.Set("name", "other")
	roomTestRequest(t, ctx, left, http.MethodGet, path+"?"+filters.Encode(), operator.AccessToken, "", http.StatusBadRequest, nil)
	var exact tournaments.Instance
	roomTestRequest(t, ctx, right, http.MethodGet, path+"/"+oldest.ID, operator.AccessToken, "", http.StatusOK, &exact)
	if exact.ID != oldest.ID {
		t.Fatalf("wrong exact result: %+v", exact)
	}
	roomTestRequest(t, ctx, left, http.MethodGet, path+"?id="+oldest.ID, operator.AccessToken, "", http.StatusOK, &second)
	if len(second.Tournaments) != 1 || second.Tournaments[0].ID != oldest.ID || second.NextCursor != "" {
		t.Fatalf("wrong exact filter: %+v", second)
	}
	roomTestRequest(t, ctx, right, http.MethodGet, path+"?id="+oldest.ID+"&id="+oldest.ID, operator.AccessToken, "", http.StatusBadRequest, nil)
	roomTestRequest(t, ctx, right, http.MethodGet, path+"/missing-"+rand.Text(), operator.AccessToken, "", http.StatusNotFound, nil)
	roomTestRequest(t, ctx, right, http.MethodGet, path+"/"+oldest.ID, moderator.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, right, http.MethodGet, path, game.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, right, http.MethodGet, "/v1/tournaments?name=exploration", game.AccessToken, "", http.StatusBadRequest, nil)
}
