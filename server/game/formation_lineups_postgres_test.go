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

	remove := func(id string) error {
		req := httptest.NewRequestWithContext(ctx, http.MethodDelete, "/", nil)
		req.SetPathValue("formation", id)
		return s.deleteFormation(httptest.NewRecorder(), req, session.Identity)
	}
	active, err := readFormation(ctx, store.DB(), owner.AccountID, "")
	if err != nil || !active.Active || !slices.Equal(active.Characters, []string{owner.ID}) {
		t.Fatalf("a new account did not have an active formation: %+v (%v)", active, err)
	}
	if err := remove(active.ID); !errors.Is(err, errActiveFormation) {
		t.Fatalf("deleting the only formation returned %v", err)
	}
	create := func(name string) error {
		input := fmt.Sprintf(`{"name":%q,"character_ids":[%q]}`, name, owner.ID)
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(input))
		return s.saveFormation(httptest.NewRecorder(), req, session.Identity)
	}
	const concurrent = maxSavedFormations + 2
	results := make(chan error, concurrent)
	for i := range concurrent {
		go func() { results <- create(fmt.Sprintf("Formation %d", i)) }()
	}
	created := 0
	for range concurrent {
		switch err := <-results; {
		case err == nil:
			created++
		case !errors.Is(err, errFormationLimit):
			t.Errorf("creating formation: %v", err)
		}
	}
	teams, err := readFormations(ctx, store.DB(), owner.AccountID)
	if err != nil || len(teams) != maxSavedFormations || created != maxSavedFormations-1 {
		t.Fatalf("formation capacity was not enforced: %d created, %+v (%v)", created, teams, err)
	}
	if err := remove(teams[1].ID); err != nil {
		t.Fatal(err)
	}
	if err := create("Replacement"); err != nil {
		t.Fatalf("deleting a formation did not free a slot: %v", err)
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
	saved, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (Formation, error) {
		if err := lockFormationSave(ctx, tx, owner.AccountID); err != nil {
			return Formation{}, err
		}
		return writeFormation(ctx, tx, owner.AccountID, Formation{Name: "Partner", Characters: []string{partner.ID}})
	})
	if err != nil {
		t.Fatal(err)
	}
	lineup := &DungeonLineup{Slots: 3, LockedSlots: []string{"", "guide"}, Trials: []DungeonTrial{
		{Key: "guide", Template: owner.Template, Profile: json.RawMessage(`{"attributes":{"attack_damage":87}}`)},
		{Key: "visitor", Template: owner.Template, Profile: json.RawMessage(`{}`)},
	}}
	if err := lineup.validate(s.templates, s.layouts["forest-trial"].ProjectileSkills()); err != nil {
		t.Fatal(err)
	}
	activity := Activity{Key: "forest-trial", ActivityRule: ActivityRule{Dungeon: &DungeonRule{Lineup: lineup}}}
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
	teams, err := readFormations(ctx, store.DB(), owner.AccountID)
	if err != nil || len(teams) != 2 || !teams[0].Active || teams[1].ID != saved.ID {
		t.Fatalf("temporary choices changed the saved formations: %+v (%v)", teams, err)
	}
}
