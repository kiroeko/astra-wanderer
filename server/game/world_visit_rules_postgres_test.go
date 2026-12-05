package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/scene"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func TestPostgresWorldVisitUnlockAndApprovalWindow(t *testing.T) {
	store := testStore(t)
	s, owner, save := progressionFixture(t, store)
	_, first, firstSave := progressionFixture(t, store)
	_, second, _ := progressionFixture(t, store)
	ctx := t.Context()
	for _, account := range []string{owner.AccountID, first.AccountID, second.AccountID} {
		finishFixtureTutorial(t, store, account)
	}
	ownerLogin := fixtureGameSession(t, store, owner.AccountID)
	firstLogin, secondLogin := fixtureGameSession(t, store, first.AccountID), fixtureGameSession(t, store, second.AccountID)
	api, err := backend.NewAPI(store, &backend.Rooms{}, backend.APIOptions{Templates: s.templates.Public()})
	if err != nil {
		t.Fatal(err)
	}
	s.registerWorldVisits(api)
	act := func(method, path string, actor backend.Session) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, method, path, nil)
		req.Header.Set("Authorization", "Bearer "+actor.AccessToken)
		reply := httptest.NewRecorder()
		api.ServeHTTP(reply, req)
		return reply
	}
	apply := func(account string, amount int64) {
		t.Helper()
		_, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, s.awardPlayerExperience(ctx, tx, account, "visit-test", amount)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	const path = "/v1/player-save/world-visits"
	apply(first.AccountID, s.progression.ExperienceThresholds[4])
	apply(second.AccountID, s.progression.ExperienceThresholds[4])
	apply(owner.AccountID, s.progression.ExperienceThresholds[3])
	if reply := act(http.MethodPost, path+"/"+ownerLogin.ID, firstLogin); reply.Code != http.StatusConflict {
		t.Fatalf("level four opened the world: %d %s", reply.Code, reply.Body)
	}
	apply(owner.AccountID, s.progression.ExperienceThresholds[4]-s.progression.ExperienceThresholds[3])
	var policy string
	var open bool
	if err := store.DB().QueryRowContext(ctx, `SELECT visit_policy,visits_open FROM world_states WHERE id=$1`, save.WorldID).
		Scan(&policy, &open); err != nil || policy != "friends_request" || !open {
		t.Fatalf("level five did not set the default: %q %t (%v)", policy, open, err)
	}
	if reply := act(http.MethodPost, path+"/"+ownerLogin.ID, firstLogin); reply.Code != http.StatusForbidden {
		t.Fatalf("stranger request bypassed the default: %d %s", reply.Code, reply.Body)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE world_states SET visit_policy='anyone_request' WHERE id=$1`, save.WorldID); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	replies := make(chan int, 2)
	for _, requester := range []backend.Session{firstLogin, secondLogin} {
		go func() {
			<-start
			replies <- act(http.MethodPost, path+"/"+ownerLogin.ID, requester).Code
		}()
	}
	close(start)
	if left, right := <-replies, <-replies; left+right != http.StatusNoContent+http.StatusConflict {
		t.Fatalf("only one application should start: %d %d", left, right)
	}
	list := func() []admission.VisitRequest {
		t.Helper()
		reply := act(http.MethodGet, path, ownerLogin)
		var requests []admission.VisitRequest
		if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &requests) != nil {
			t.Fatalf("read requests: %d %s", reply.Code, reply.Body)
		}
		return requests
	}
	pending := list()
	if len(pending) != 1 || pending[0].ExpiresAt == nil || pending[0].ExpiresAt.Sub(pending[0].RequestedAt) != 20*time.Second {
		t.Fatalf("wrong approval window: %+v", pending)
	}
	party, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (dungeons.Party, error) {
		return dungeons.CreatePartyTx(ctx, tx, dungeons.Party{
			ID: rand.Text(), Owner: first.AccountID, World: firstSave.WorldID, SourceRoom: rand.Text(),
			SourceMap: firstSave.WorldMode, SourceEpoch: epochKey(1), Activity: "timed-dungeon", Entrance: "gate",
			Members: []dungeons.PartyMember{{Account: first.AccountID}, {Account: owner.AccountID}},
		}, rand.Text(), gameplayReplyWindow, nil)
	})
	if err != nil || party.Member(owner.AccountID).Account == "" || party.Member(owner.AccountID).Accepted {
		t.Fatalf("a pending visit request blocked that account from receiving a dungeon invitation: %+v (%v)", party, err)
	}
	winner, other := firstLogin, secondLogin
	if pending[0].ApplicantID == secondLogin.ID {
		winner, other = secondLogin, firstLogin
	}
	if reply := act(http.MethodPost, path+"/"+ownerLogin.ID, winner); reply.Code != http.StatusNoContent {
		t.Fatalf("the same request could not retry: %d %s", reply.Code, reply.Body)
	}
	if retried := list(); len(retried) != 1 || !retried[0].ExpiresAt.Equal(*pending[0].ExpiresAt) {
		t.Fatalf("resubmitting refreshed the fixed approval deadline: %+v", retried)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE personal_world_visit_requests
		SET approval_deadline=statement_timestamp()-interval '1 millisecond' WHERE world_id=$1`, save.WorldID); err != nil {
		t.Fatal(err)
	}
	if expired := list(); len(expired) != 0 {
		t.Fatalf("expired application stayed visible: %+v", expired)
	}
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, admission.ResolveVisitTx(ctx, tx, save.WorldID, ownerLogin.ID, winner.ID, "", true)
	}); !postgres.IsMissing(err) {
		t.Fatalf("late approval: %v", err)
	}
	if reply := act(http.MethodPost, path+"/"+ownerLogin.ID, other); reply.Code != http.StatusNoContent {
		t.Fatalf("expiry left the owner's application slot blocked: %d %s", reply.Code, reply.Body)
	}
}

func TestPostgresReleasedVisitReturnsHomeWhenTargetCloses(t *testing.T) {
	store := testStore(t)
	s, guest, own := progressionFixture(t, store)
	_, outside, previous := progressionFixture(t, store)
	_, _, destination := progressionFixture(t, store)
	ctx := t.Context()
	finishFixtureTutorial(t, store, guest.AccountID)
	session := fixtureGameSession(t, store, guest.AccountID)
	origin := scene.VisitOrigin{World: own.WorldID, Landing: scene.Landing{Mode: own.WorldMode, Position: own.Position}}
	rawOrigin, _ := json.Marshal(origin)
	rawSource, _ := json.Marshal(admission.WorldSeat{World: previous.WorldID, Owner: outside.AccountID, Room: "lost-source"})
	rawTarget, _ := json.Marshal(scene.Landing{Mode: destination.WorldMode, Position: destination.Position})
	if _, err := store.DB().ExecContext(ctx, `UPDATE player_saves SET visit_origin=$2::jsonb,away=TRUE WHERE account_id=$1`,
		guest.AccountID, rawOrigin); err != nil {
		t.Fatal(err)
	}
	const moveID = "failed-destination-visit"
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO player_world_visit_moves
		(account_id,id,session_id,character_id,source,target_world,target,released) VALUES($1,$2,$3,$4,$5::jsonb,$6,$7::jsonb,TRUE)`,
		guest.AccountID, moveID, session.SessionID, guest.ID, rawSource, destination.WorldID, rawTarget); err != nil {
		t.Fatal(err)
	}
	calls := 0
	s.VisitSavedWorldAt = func(_ context.Context, user identity.Identity, character, world, mode string, position worlds.PersonalPosition) (admission.Grant, error) {
		calls++
		if world == destination.WorldID {
			return admission.Grant{}, admission.ErrWorldOwnerOffline
		}
		if world != origin.World || mode != origin.Mode || position != origin.Position ||
			user.ID != guest.AccountID || character != guest.ID || user.SessionID != session.SessionID {
			t.Fatalf("wrong fallback destination: %s %s %+v", world, mode, position)
		}
		return admission.Grant{Room: directory.RoomView{ID: "safe-return", WorldID: world}, Character: character, ExpiresAt: time.Now().Add(time.Minute)}, nil
	}
	for range 2 {
		grant, err := s.runVisitMove(ctx, moveID, session.SessionID)
		if err != nil || grant.Room.ID != "safe-return" {
			t.Fatalf("return did not converge on one seat: %+v (%v)", grant, err)
		}
	}
	if calls != 2 {
		t.Fatalf("repeated operation allocated an extra seat: %d calls including the failure", calls)
	}
	resumed, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (scene.VisitMove, error) {
		return s.stageWorldVisitTx(ctx, tx, session.Identity, destination.WorldID, false)
	})
	if err != nil || resumed.ID != moveID || resumed.Grant == nil || resumed.Grant.Room.WorldID != own.WorldID {
		t.Fatalf("retrying the original destination lost its safe return: %+v (%v)", resumed, err)
	}
	current, err := readPlayerSave(ctx, store.DB(), guest.AccountID)
	if err != nil || current.visitOrigin != nil || current.WorldID != own.WorldID {
		t.Fatalf("fallback did not persist the completed visit return: %+v (%v)", current, err)
	}
}
