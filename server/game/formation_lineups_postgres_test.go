package game

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresSavedFormationLimit(t *testing.T) {
	store := testStore(t)
	s, owner, _ := progressionFixture(t, store)
	ctx := t.Context()
	session, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (identity.Session, error) {
		return identity.IssueSession(ctx, tx, identity.Identity{
			Account: identity.Account{ID: owner.AccountID}, Scope: "game", SessionID: rand.Text(),
		}, "")
	})
	if err != nil {
		t.Fatal(err)
	}

	api, err := backend.NewAPI(store, &backend.Rooms{}, backend.APIOptions{Templates: s.templates.Public()})
	if err != nil {
		t.Fatal(err)
	}
	s.registerFormations(api)
	call := func(method, suffix, payload string, want int) *httptest.ResponseRecorder {
		t.Helper()
		const path = "/v1/player-save/formations"
		r := httptest.NewRequestWithContext(ctx, method, path+suffix, strings.NewReader(payload))
		r.Header.Set("Authorization", "Bearer "+session.AccessToken)
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("formation %s %s = %d, want %d: %s", method, suffix, w.Code, want, w.Body)
		}
		return w
	}
	active, err := formations.Read(ctx, store.DB(), owner.AccountID, "")
	if err != nil || !active.Active || !slices.Equal(active.Characters, []string{owner.ID}) {
		t.Fatalf("a new account did not have an active formation: %+v (%v)", active, err)
	}
	call(http.MethodDelete, "/"+active.ID, "", http.StatusMethodNotAllowed)
	call(http.MethodPut, "/"+active.ID, `{"name":"Active","character_ids":[]}`, http.StatusConflict)
	create := func(name string) error {
		_, err := s.savedFormations().Save(ctx, session.Identity, formations.Preset{Name: name, Characters: []string{owner.ID}})
		return err
	}
	const concurrent = formations.Limit + 2
	results := make(chan error, concurrent)
	for i := range concurrent {
		go func() { results <- create(fmt.Sprintf("Formation %d", i)) }()
	}
	created := 0
	for range concurrent {
		switch err := <-results; {
		case err == nil:
			created++
		case !errors.Is(err, formations.ErrLimit):
			t.Errorf("creating formation: %v", err)
		}
	}
	teams, err := formations.List(ctx, store.DB(), owner.AccountID)
	if err != nil || len(teams) != formations.Limit || created != formations.Limit-1 {
		t.Fatalf("formation capacity was not enforced: %d created, %+v (%v)", created, teams, err)
	}
	inactive := teams[1].ID
	call(http.MethodDelete, "/"+inactive, "", http.StatusMethodNotAllowed)
	for range 2 {
		w := call(http.MethodPut, "/"+inactive, `{"name":"Saved empty team","character_ids":[]}`, http.StatusOK)
		var updated formations.Preset
		if err := json.Unmarshal(w.Body.Bytes(), &updated); err != nil || updated.ID != inactive ||
			updated.Characters == nil || len(updated.Characters) != 0 || updated.Active {
			t.Fatalf("unexpected empty formation: %+v (%v)", updated, err)
		}
	}
	call(http.MethodPut, "/"+inactive+"/active", "", http.StatusConflict)
	if err := create("Replacement"); !errors.Is(err, formations.ErrLimit) {
		t.Fatalf("clearing a formation freed its slot: %v", err)
	}
}

func TestPostgresDungeonChoosesOneRunLineupAndKeepsLockedTrial(t *testing.T) {
	store := testStore(t)
	s, owner, _ := progressionFixture(t, store)
	ctx := t.Context()
	partner, err := store.CreateCharacter(ctx, owner.AccountID, "Partner", owner.Template, owner.Save.Data)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (formations.Preset, error) {
		if err := formations.LockSaveTx(ctx, tx, owner.AccountID); err != nil {
			return formations.Preset{}, err
		}
		return formations.SaveTx(ctx, tx, owner.AccountID, formations.Preset{Name: "Partner", Characters: []string{partner.ID}})
	})
	if err != nil {
		t.Fatal(err)
	}
	lineup := &dungeons.Lineup{Slots: 3, LockedSlots: []string{"", "guide"}, Trials: []dungeons.Trial{
		{Key: "guide", Template: owner.Template, Profile: json.RawMessage(`{"attributes":{"attack_damage":87}}`)},
		{Key: "visitor", Template: owner.Template, Profile: json.RawMessage(`{}`)},
	}}
	if err := lineup.Validate(s.templates, s.layouts["forest-trial"]); err != nil {
		t.Fatal(err)
	}
	activity := Activity{Key: "forest-trial", ActivityRule: ActivityRule{Dungeon: &dungeons.Rule{Lineup: lineup}}}
	check := func(choice *DungeonSelection, active string, members ...string) {
		t.Helper()
		result, err := s.resolveDungeonFormation(ctx, store.DB(), activity, owner.AccountID, choice)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, member := range result.Members {
			ids = append(ids, member.ID)
			if member.ID == "trial.guide" && *member.Profile.Attributes.Effective().Damage != 87 {
				t.Fatal("the locked trial character did not retain its own attributes")
			}
		}
		if !slices.Equal(ids, members) || result.Active != active {
			t.Fatalf("resolved %v with active %q, want %v with active %q", ids, result.Active, members, active)
		}
	}
	check(nil, owner.ID, owner.ID, "trial.guide")
	check(&DungeonSelection{FormationID: saved.ID}, partner.ID, partner.ID, "trial.guide")
	check(&DungeonSelection{Slots: []DungeonSlot{{Trial: "visitor"}, {Character: partner.ID}}, Active: 1},
		"trial.guide", "trial.visitor", "trial.guide", partner.ID)
	check(&DungeonSelection{Slots: []DungeonSlot{}}, "trial.guide", "trial.guide")

	for _, choice := range []DungeonSelection{
		{FormationID: saved.ID, Slots: []DungeonSlot{{Character: owner.ID}}},
		{Slots: []DungeonSlot{{Trial: "guide"}}},
		{Slots: []DungeonSlot{{Character: owner.ID}, {Character: owner.ID}}},
		{Slots: []DungeonSlot{{Character: owner.ID}, {Trial: "visitor"}, {Character: partner.ID}}},
	} {
		if _, err := s.resolveDungeonFormation(ctx, store.DB(), activity, owner.AccountID, &choice); !errors.Is(err, postgres.ErrInvalid) {
			t.Errorf("invalid selection %+v returned %v", choice, err)
		}
	}
	check(nil, owner.ID, owner.ID, "trial.guide")
	teams, err := formations.List(ctx, store.DB(), owner.AccountID)
	if err != nil || len(teams) != 2 || !teams[0].Active || teams[1].ID != saved.ID {
		t.Fatalf("temporary choices changed the saved formations: %+v (%v)", teams, err)
	}
}
