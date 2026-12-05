package game

import (
	"crypto/rand"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

func TestPostgresDungeonInviteChecksQualificationBeforePreparation(t *testing.T) {
	store := testStore(t)
	service, host, save := progressionFixture(t, store)
	_, guest, _ := progressionFixture(t, store)
	finishFixtureTutorial(t, store, guest.AccountID)
	session := fixtureGameSession(t, store, guest.AccountID)
	api, err := backend.NewAPI(store, &backend.Rooms{}, backend.APIOptions{Templates: service.templates.Public()})
	if err != nil {
		t.Fatal(err)
	}
	service.registerDungeonParties(api)
	ctx := t.Context()
	activity := Activity{Key: "trial-qualification", WorldPartyCapacity: 2,
		ActivityRule: ActivityRule{Dungeon: &DungeonRule{
			Unlock: &DungeonUnlock{Entrance: "gate"}, Quota: &DungeonQuota{Count: 1},
		}}}
	service.SetActivities([]Activity{activity})
	openParty := func() DungeonParty {
		t.Helper()
		result, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (DungeonParty, error) {
			return insertDungeonParty(ctx, tx, DungeonParty{
				ID: rand.Text(), Owner: host.AccountID, World: save.WorldID, SourceRoom: rand.Text(),
				SourceMap: save.WorldMode, SourceEpoch: epochKey(1), Activity: activity.Key, Entrance: "gate",
				Members: []DungeonPartyMember{{Account: host.AccountID}, {Account: guest.AccountID}},
			}, rand.Text())
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	party := openParty()
	accept := func(id string, want int, accepted bool) {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/dungeon-parties/"+id+"/accept", nil)
		r.Header.Set("Authorization", "Bearer "+session.AccessToken)
		out := httptest.NewRecorder()
		api.ServeHTTP(out, r)
		if out.Code != want {
			t.Fatalf("accept invitation = %d, want %d: %s", out.Code, want, out.Body)
		}
		current, err := readDungeonParty(ctx, store.DB(), id, guest.AccountID)
		if err != nil || current.member(guest.AccountID).Accepted != accepted {
			t.Fatalf("unexpected persisted member: %+v (%v)", current, err)
		}
	}
	write := func(statement string, args ...any) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	accept(party.ID, http.StatusForbidden, false)
	write("INSERT INTO dungeon_unlocks(account_id,activity_key) VALUES($1,$2)", guest.AccountID, activity.Key)
	write("INSERT INTO dungeon_reward_usage(account_id,activity_key,period,claims) VALUES($1,$2,$3,1)",
		guest.AccountID, activity.Key, activity.dungeonPeriod(time.Now()))
	accept(party.ID, http.StatusConflict, false)
	write("DELETE FROM dungeon_reward_usage WHERE account_id=$1", guest.AccountID)
	activity.Dungeon.Schedule = &DungeonSchedule{OpensAt: time.Now().Add(time.Hour), EndsAt: time.Now().Add(2 * time.Hour)}
	service.SetActivities([]Activity{activity})
	accept(party.ID, http.StatusConflict, false)
	activity.Dungeon.Schedule = nil
	service.SetActivities([]Activity{activity})
	accept(party.ID, http.StatusOK, true)
	accept(party.ID, http.StatusOK, true)

	expired := openParty()
	write("UPDATE dungeon_parties SET ready_until=statement_timestamp() WHERE id=$1", expired.ID)
	accept(expired.ID, http.StatusConflict, false)
}
