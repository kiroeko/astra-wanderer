package game

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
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
		ActivityRule: ActivityRule{Dungeon: &dungeons.Rule{
			Unlock: &dungeons.Unlock{Entrance: "gate"}, Quota: &dungeons.Quota{Count: 1},
		}}}
	service.SetActivities([]Activity{activity})
	openParty := func() dungeons.Party {
		t.Helper()
		result, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (dungeons.Party, error) {
			return dungeons.CreatePartyTx(ctx, tx, dungeons.Party{
				ID: rand.Text(), Owner: host.AccountID, World: save.WorldID, SourceRoom: rand.Text(),
				SourceMap: save.WorldMode, SourceEpoch: epochKey(1), Activity: activity.Key, Entrance: "gate",
				Members: []dungeons.PartyMember{{Account: host.AccountID}, {Account: guest.AccountID}},
			}, rand.Text(), gameplayReplyWindow, nil)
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
		current, err := dungeons.ReadParty(ctx, store.DB(), id, guest.AccountID)
		if err != nil || current.Member(guest.AccountID).Accepted != accepted {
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
		guest.AccountID, activity.Key, activity.Dungeon.ClaimPeriod(time.Now()))
	accept(party.ID, http.StatusConflict, false)
	write("DELETE FROM dungeon_reward_usage WHERE account_id=$1", guest.AccountID)
	activity.Dungeon.Schedule = &dungeons.Schedule{OpensAt: time.Now().Add(time.Hour), EndsAt: time.Now().Add(2 * time.Hour)}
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

func TestPostgresDungeonInviteDeadlineAndExclusiveRecipient(t *testing.T) {
	store := testStore(t)
	service, host, home := progressionFixture(t, store)
	_, other, otherHome := progressionFixture(t, store)
	_, guest, _ := progressionFixture(t, store)
	finishFixtureTutorial(t, store, guest.AccountID)
	session := fixtureGameSession(t, store, guest.AccountID)
	api, err := backend.NewAPI(store, &backend.Rooms{}, backend.APIOptions{Templates: service.templates.Public()})
	if err != nil {
		t.Fatal(err)
	}
	service.registerDungeonParties(api)
	service.SetActivities([]Activity{{Key: "invite-time", WorldPartyCapacity: 2, ActivityRule: ActivityRule{Dungeon: &dungeons.Rule{}}}})
	ctx := t.Context()
	type sender struct{ account, world, mode string }
	first := sender{host.AccountID, home.WorldID, home.WorldMode}
	second := sender{other.AccountID, otherHome.WorldID, otherHome.WorldMode}
	open := func(from sender, key string) (dungeons.Party, error) {
		return postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (dungeons.Party, error) {
			return dungeons.CreatePartyTx(ctx, tx, dungeons.Party{
				ID: rand.Text(), Owner: from.account, World: from.world, SourceRoom: "fixture-room", SourceMap: from.mode,
				SourceEpoch: epochKey(1), Activity: "invite-time", Entrance: "gate",
				Members: []dungeons.PartyMember{{Account: from.account}, {Account: guest.AccountID}},
			}, key, gameplayReplyWindow, nil)
		})
	}
	request := func(method, party, suffix string, want int, code string) {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, method, "/v1/dungeon-parties/"+party+suffix, nil)
		req.Header.Set("Authorization", "Bearer "+session.AccessToken)
		out := httptest.NewRecorder()
		api.ServeHTTP(out, req)
		if out.Code != want || code != "" && !strings.Contains(out.Body.String(), code) {
			t.Fatalf("%s %s = %d, want %d %q: %s", method, suffix, out.Code, want, code, out.Body)
		}
	}
	type result struct {
		party dungeons.Party
		from  sender
		err   error
	}
	start := make(chan struct{})
	opened := make(chan result, 2)
	for _, from := range []sender{first, second} {
		go func() {
			<-start
			party, err := open(from, "first-invite")
			opened <- result{party, from, err}
		}()
	}
	close(start)
	winner, loser := <-opened, <-opened
	if winner.err != nil {
		winner, loser = loser, winner
	}
	if winner.err != nil || !errors.Is(loser.err, dungeons.ErrInviteBusy) {
		t.Fatalf("concurrent invites: winner %v, loser %v", winner.err, loser.err)
	}
	if difference := winner.party.ReadyUntil.Sub(winner.party.InviteUntil); difference != 70*time.Second {
		t.Fatalf("20 second invite did not have its own deadline: %v before prepare deadline", difference)
	}
	replayed, err := open(winner.from, "first-invite")
	if err != nil || replayed.ID != winner.party.ID || !replayed.InviteUntil.Equal(winner.party.InviteUntil) {
		t.Fatalf("invite retry changed the original deadline: %+v (%v)", replayed, err)
	}
	request(http.MethodDelete, winner.party.ID, "/membership", http.StatusNoContent, "")
	party, err := open(loser.from, "after-decline")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, "UPDATE dungeon_parties SET invite_until=clock_timestamp() WHERE id=$1", party.ID); err != nil {
		t.Fatal(err)
	}
	request(http.MethodPost, party.ID, "/accept", http.StatusConflict, "dungeon_invite_expired")
	visible, err := dungeons.ListParties(ctx, store.DB(), guest.AccountID)
	if err != nil || len(visible) != 0 {
		t.Fatalf("expired invitation still visible: %+v (%v)", visible, err)
	}
	newParty, err := open(winner.from, "after-expiry")
	if err != nil {
		t.Fatal(err)
	}
	request(http.MethodPost, newParty.ID, "/accept", http.StatusOK, "")
	request(http.MethodPost, newParty.ID, "/accept", http.StatusOK, "")
}
