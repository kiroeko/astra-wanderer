package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/presence"
)

func TestPostgresFriendAccessAndPlayPresence(t *testing.T) {
	store := testStore(t)
	s, first, _ := progressionFixture(t, store)
	_, second, _ := progressionFixture(t, store)
	viewer, peer := fixtureGameSession(t, store, first.AccountID), fixtureGameSession(t, store, second.AccountID)
	ctx := t.Context()
	inDungeon := false
	s.HasDungeonSeat = func(_ context.Context, tx *sql.Tx, account, _ string) (bool, error) {
		if tx == nil || account != viewer.ID {
			t.Fatal("removal guard did not run in the actor's transaction")
		}
		return inDungeon, nil
	}
	api, err := backend.NewAPI(store, &backend.Rooms{}, backend.APIOptions{Templates: s.templates.Public(),
		Friends: backend.PlayerFriendPolicy{CheckAccess: s.RequireFriendAccess,
			CheckRemoval: s.RequireFriendRemoval, RequireLiveSeat: true}})
	if err != nil {
		t.Fatal(err)
	}
	call := func(user backend.Session, method, path, body string, want int, dest any) {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+user.AccessToken)
		res := httptest.NewRecorder()
		api.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, res.Code, want, res.Body)
		}
		if dest != nil {
			if err := json.NewDecoder(res.Body).Decode(dest); err != nil {
				t.Fatal(err)
			}
		}
	}
	const friends = "/v1/social/friends"
	const follow = "/v1/presence/follows"
	request := friends + "/" + peer.ID + "/request"
	call(viewer, http.MethodGet, friends, "", http.StatusForbidden, nil)
	call(viewer, http.MethodPost, request, "", http.StatusForbidden, nil)
	call(viewer, http.MethodGet, "/v1/presence/live", "", http.StatusForbidden, nil)
	setLevel := func(user backend.Session, level int) {
		t.Helper()
		_, err := store.DB().ExecContext(ctx, "UPDATE player_saves SET player_experience=$2 WHERE account_id=$1",
			user.ID, s.progression.ExperienceThresholds[level-1])
		if err != nil {
			t.Fatal(err)
		}
	}
	setLevel(viewer, 4)
	call(viewer, http.MethodGet, friends, "", http.StatusForbidden, nil)
	setLevel(viewer, 5)
	setLevel(peer, 5)
	call(viewer, http.MethodPost, request, "", http.StatusNoContent, nil)
	call(viewer, http.MethodPost, request, "", http.StatusConflict, nil)
	call(peer, http.MethodPost, friends+"/"+viewer.ID+"/accept", "", http.StatusNoContent, nil)
	call(viewer, http.MethodPut, follow+"/"+peer.ID, "", http.StatusNoContent, nil)
	call(peer, http.MethodPost, "/v1/presence", "", http.StatusNoContent, nil)
	checkPresence := func(want bool) {
		t.Helper()
		var list []backend.PublicAccount
		var followed []backend.PresenceStatus
		call(viewer, http.MethodGet, friends, "", http.StatusOK, &list)
		call(viewer, http.MethodGet, follow, "", http.StatusOK, &followed)
		if len(list) != 1 || list[0].Online != want || len(followed) != 1 || followed[0].Online != want {
			t.Fatalf("presence expected %v in both views: friends %+v follows %+v", want, list, followed)
		}
	}
	checkPresence(false)
	if err := presence.RenewLiveSeats(ctx, store.DB(), []string{peer.SessionID}); err != nil {
		t.Fatal(err)
	}
	checkPresence(true)
	if _, err := store.DB().ExecContext(ctx, "UPDATE account_presence SET play_until=statement_timestamp() WHERE session_id=$1", peer.SessionID); err != nil {
		t.Fatal(err)
	}
	call(peer, http.MethodPost, "/v1/presence", "", http.StatusNoContent, nil)
	checkPresence(false)
	inDungeon = true
	call(viewer, http.MethodDelete, friends+"/"+peer.ID, "", http.StatusConflict, nil)
	call(viewer, http.MethodDelete, friends, `{"account_ids":["`+peer.ID+`"]}`, http.StatusConflict, nil)
	checkPresence(false)
	inDungeon = false
	call(viewer, http.MethodDelete, friends+"/"+peer.ID, "", http.StatusNoContent, nil)
}
