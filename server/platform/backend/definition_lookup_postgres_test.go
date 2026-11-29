package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
)

func TestPostgresDefinitionLookupsAcrossHosts(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()

	t.Run("scoreboards", func(t *testing.T) {
		one, err := first.Scoreboards.Create(ctx, scoreboards.Definition{
			Key: rand.Text(), Name: "First board", Order: scoring.Ascending, Rule: scoring.Best,
			ResetSeconds: 60, MaxSubmissions: 7,
		})
		if err != nil {
			t.Fatal(err)
		}
		two, err := second.Scoreboards.Create(ctx, scoreboards.Definition{
			Key: rand.Text(), Name: "Second board", Order: scoring.Descending, Rule: scoring.Increment,
		})
		if err != nil {
			t.Fatal(err)
		}
		boards, err := first.Scoreboards.LookupDefinitions(ctx, []string{two.ID, one.Key, rand.Text(), one.ID, two.ID})
		if err != nil || len(boards) != 2 || boards[0].ID != two.ID || boards[1].ID != one.ID ||
			boards[0].Definition != two.Definition || boards[1].Definition != one.Definition {
			t.Fatalf("exact board lookup returned %+v: %v", boards, err)
		}
		if err := first.Scoreboards.Delete(ctx, one.ID); err != nil {
			t.Fatal(err)
		}
		recreated, err := second.Scoreboards.Create(ctx, one.Definition)
		if err != nil || recreated.ID == one.ID {
			t.Fatalf("recreating the board did not produce a new instance: %+v %v", recreated, err)
		}
		boards, err = first.Scoreboards.LookupDefinitions(ctx, []string{one.ID, recreated.ID})
		if err != nil || len(boards) != 1 || boards[0].ID != recreated.ID {
			t.Fatalf("retired board ID resolved against its replacement: %+v %v", boards, err)
		}
		checkDefinitionLookupArguments(t, ctx, first.Scoreboards.LookupDefinitions, recreated.ID, scoreboards.ErrInvalid)
	})

	t.Run("tournaments", func(t *testing.T) {
		operator := roomTestSession(t, ctx, first, Admin, "operator")
		player, character := roomTestPlayer(t, ctx, second)
		now := time.Now().UTC().Truncate(time.Microsecond)
		mode := rand.Text()
		schedule := tournaments.Schedule{Mode: mode, Name: "Second tournament", StartsAt: now.Add(-time.Minute),
			EndsAt: now.Add(time.Hour), RewardGold: 8, MaxEntrants: 3, MaxAttempts: 2}
		one, err := first.tournamentAdmin.Create(ctx, operator.ID, schedule)
		if err != nil {
			t.Fatal(err)
		}
		schedule.Name = "Third tournament"
		schedule.StartsAt = now.Add(time.Hour)
		schedule.EndsAt = now.Add(2 * time.Hour)
		two, err := second.tournamentAdmin.Create(ctx, operator.ID, schedule)
		if err != nil {
			t.Fatal(err)
		}
		if err := second.tournamentPlayers.Enter(ctx, one.ID, player.ID, character.ID); err != nil {
			t.Fatal(err)
		}
		canceled, err := first.tournamentAdmin.CancelTrusted(ctx, two.ID, "Fixture canceled")
		if err != nil {
			t.Fatal(err)
		}
		events, err := second.Tournaments.LookupDefinitions(ctx, []string{two.ID, mode, one.ID, two.ID})
		if err != nil || len(events) != 2 || events[0].ID != two.ID || events[0].CanceledAt == nil ||
			!events[0].CanceledAt.Equal(canceled.CanceledAt) || events[1].ID != one.ID ||
			events[1].EntrantCount != 1 || events[1].MaxEntrants != 3 || events[1].MaxAttempts != 2 {
			t.Fatalf("exact tournament lookup or retained history changed: %+v %v", events, err)
		}
		checkDefinitionLookupArguments(t, ctx, second.Tournaments.LookupDefinitions, one.ID, tournaments.ErrInvalid)
	})

	t.Run("guilds", func(t *testing.T) {
		owner := roomTestSession(t, ctx, first, Player, "game")
		otherOwner := roomTestSession(t, ctx, second, Player, "game")
		member := roomTestSession(t, ctx, second, Player, "game")
		one, err := first.Guilds.Create(ctx, owner.ID, "L-"+rand.Text(), true)
		if err != nil {
			t.Fatal(err)
		}
		two, err := second.Guilds.Create(ctx, otherOwner.ID, "L-"+rand.Text(), false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := second.Guilds.Join(ctx, one.ID, member.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := first.db.ExecContext(ctx, `UPDATE guilds SET metadata = '{"operator_only":"private"}', description = 'Public profile' WHERE id = $1`,
			two.ID); err != nil {
			t.Fatal(err)
		}
		foundGuilds, err := second.Guilds.LookupDefinitions(ctx, []string{two.ID, one.Name, one.ID, two.ID})
		if err != nil || len(foundGuilds) != 2 || foundGuilds[0].ID != two.ID || foundGuilds[0].Open ||
			foundGuilds[0].Description != "Public profile" || foundGuilds[1].ID != one.ID || foundGuilds[1].Size != 2 ||
			len(foundGuilds[0].Members)+len(foundGuilds[1].Members) != 0 {
			t.Fatalf("exact guild projection changed: %+v %v", foundGuilds, err)
		}
		encoded, err := json.Marshal(foundGuilds[0])
		if err != nil || bytes.Contains(encoded, []byte("operator_only")) || bytes.Contains(encoded, []byte("\"metadata\"")) {
			t.Fatalf("operator fields leaked into the guild projection: %s %v", encoded, err)
		}
		if err := second.Guilds.DeleteOwned(ctx, two.ID, otherOwner.ID); err != nil {
			t.Fatal(err)
		}
		foundGuilds, err = first.Guilds.LookupDefinitions(ctx, []string{two.ID, one.ID})
		if err != nil || len(foundGuilds) != 1 || foundGuilds[0].ID != one.ID {
			t.Fatalf("deleted guild was returned: %+v %v", foundGuilds, err)
		}
		checkDefinitionLookupArguments(t, ctx, second.Guilds.LookupDefinitions, one.ID, guilds.ErrInvalid)
	})
}

func checkDefinitionLookupArguments[T any](t *testing.T, ctx context.Context, lookup func(context.Context, []string) ([]T, error), existing string, invalid error) {
	t.Helper()
	if found, err := lookup(ctx, nil); err != nil || found == nil || len(found) != 0 {
		t.Fatalf("empty batch = %+v, %v", found, err)
	}
	if _, err := lookup(ctx, []string{existing, "bad id"}); !errors.Is(err, invalid) {
		t.Fatalf("malformed ID accepted: %v", err)
	}
	if found, err := lookup(ctx, []string{rand.Text()}); err != nil || len(found) != 0 {
		t.Fatalf("unknown ID returned %+v: %v", found, err)
	}
	const lookupLimit = 64
	limit := make([]string, lookupLimit+1)
	for i := range limit {
		limit[i] = existing
	}
	if found, err := lookup(ctx, limit[:lookupLimit]); err != nil || len(found) != 1 {
		t.Fatalf("limit-sized batch did not deduplicate: %+v %v", found, err)
	}
	if _, err := lookup(ctx, limit); !errors.Is(err, invalid) {
		t.Fatalf("oversized batch accepted: %v", err)
	}
}
