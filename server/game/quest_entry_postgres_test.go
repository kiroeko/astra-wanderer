package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresQuestEntryUsesCommittedRoomPosition(t *testing.T) {
	store := testStore(t)
	s, character, initial := progressionFixture(t, store)
	ctx := t.Context()
	finishFixtureTutorial(t, store, character.AccountID)
	session, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (identity.Session, error) {
		return identity.IssueSession(ctx, tx, identity.Identity{
			Account: identity.Account{ID: character.AccountID}, Scope: "game", SessionID: rand.Text(),
		}, "")
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := range s.quests {
		if s.quests[i].Key == "private-test" {
			s.quests[i].Entry = &quests.Entry{Trigger: quests.EnterInteract, Location: &quests.EntryLocation{
				Mode: initial.WorldMode, Position: initial.Position, Interaction: "dream-guide", Radius: 500,
			}}
			if err := s.quests[i].ValidateEntry(s.layouts); err != nil {
				t.Fatal(err)
			}
		}
	}
	room := &questEntryTestRoom{profile: character, member: RoomObservation{ID: "quest-home", Mode: initial.WorldMode,
		WorldID: initial.WorldID, Personal: true, HasActor: true, Actor: combat.WithView(netcode.ActorState{ID: 1,
			X: initial.Position.X + 600, Z: initial.Position.Z}, &combat.View{Health: 100, MaxHealth: 200})}}
	s.Exploration = room
	accept := func(quest, want string) {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, http.MethodPut, "/", nil)
		req.SetPathValue("quest", quest)
		response := httptest.NewRecorder()
		var view quests.View
		if err := s.changeQuestAcceptance(response, req, session.Identity); err != nil ||
			json.NewDecoder(response.Body).Decode(&view) != nil || view.Status != want {
			t.Fatalf("accept %s should return %s: %s / %v", quest, want, response.Body, err)
		}
	}
	accept("local-patrol", "entered")
	accept("npc-test", "accepted")
	accept("private-test", "accepted")
	cursor, err := quests.ReadCursor(ctx, store.DB(), character.AccountID, "private-test")
	if err != nil {
		t.Fatal(err)
	}
	tryWorld := func(want error) {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(fmt.Sprintf(`{"character_id":%q,"attempt":%d}`, character.ID, cursor.Attempt)))
		req.SetPathValue("quest", "private-test")
		if err := s.enterQuestWorld(httptest.NewRecorder(), req, session.Identity); !errors.Is(err, want) {
			t.Fatalf("enter variant: %v, want %v", err, want)
		}
	}
	s.OpenActivityRoom = func(_ context.Context, _ identity.Identity, _, mode string, _ json.RawMessage) (admission.Grant, error) {
		return admission.Grant{Room: directory.RoomView{CreateRoom: directory.CreateRoom{Mode: mode}}}, nil
	}
	tryWorld(quests.ErrEntry)
	act := func(action questAction, key string, want error) {
		t.Helper()
		body, err := json.Marshal(map[string]any{"character_id": character.ID, "interaction_key": key, "attempt": cursor.Attempt})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequestWithContext(ctx, http.MethodPut, "/", strings.NewReader(string(body)))
		req.SetPathValue("room", room.member.ID)
		req.SetPathValue("quest", "private-test")
		if err := s.changeRoomQuest(httptest.NewRecorder(), req, session.Identity, action); !errors.Is(err, want) {
			t.Fatalf("room quest action %d with interaction %q: %v, want %v", action, key, err, want)
		}
	}
	act(enterQuest, "dream-guide", quests.ErrEntry)
	room.member.Actor.X = initial.Position.X
	act(enterQuest, "wrong-guide", quests.ErrEntry)
	act(enterQuest, "dream-guide", nil)
	tryWorld(nil)
	variant := directory.RoomView{Owner: character.AccountID, CreateRoom: directory.CreateRoom{Mode: "skyway", Unlisted: true}}
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, s.SavePlayerActor(ctx, tx, variant, character, room.member.Actor, true)
	}); err != nil {
		t.Fatal(err)
	}
	tryWorld(nil)
	act(exitQuest, "", nil)
	tryWorld(quests.ErrEntry)
}

type questEntryTestRoom struct {
	ExplorationAccess
	ExplorationSeat
	profile characters.Profile
	member  RoomObservation
}

func (r *questEntryTestRoom) Observation() RoomObservation { return r.member }

func (r *questEntryTestRoom) WithMember(room string, caller identity.Identity, character string, run func(ExplorationSeat) error) error {
	if room != r.member.ID || caller.ID != r.profile.AccountID || character != r.profile.ID {
		return identity.ErrForbidden
	}
	return run(r)
}

func (r *questEntryTestRoom) LockCharacter(ctx context.Context, tx *sql.Tx) (characters.Profile, error) {
	locked, err := backend.LockCharacterInTx(ctx, tx, r.profile.AccountID, r.profile.ID)
	return locked.Profile, err
}
