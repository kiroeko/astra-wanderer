package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestMySQLTournamentSeriesReopensAndSettlesIsolatedInstances(t *testing.T) {
	first, second := testStore(t), testStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	at := tournamentSeriesTestClock(t, ctx, first, second)
	base := time.Date(2025, time.March, 1, 0, 0, 0, 0, time.UTC)
	at(base)
	winner, email, password := tournamentSeriesTestCharacter(t, ctx, first, "First winner")
	challenger, _, _ := tournamentSeriesTestCharacter(t, ctx, second, "Second winner")
	end := base.Add(time.Hour)
	definition := TournamentSeriesDefinition{Key: "fixed-" + rand.Text(), Mode: "fixed-mode-" + rand.Text(), Name: "Recurring event",
		StartsAt: base.Add(5 * time.Second), EndsAt: &end, DurationSeconds: 12, ResetSeconds: 30, ResetOffsetSeconds: 5,
		RewardGold: 70, RewardItem: ItemStack{Key: "series-award", Quantity: 1}}
	type outcome struct {
		series TournamentSeries
		err    error
	}
	created := make(chan outcome, 2)
	startWorkers := make(chan struct{})
	for _, host := range []*Store{first, second} {
		go func() {
			<-startWorkers
			series, err := host.CreateTournamentSeries(ctx, winner.AccountID, definition)
			created <- outcome{series: series, err: err}
		}()
	}
	close(startWorkers)
	a, b := <-created, <-created
	if a.err != nil || b.err != nil || a.series.ID == "" || a.series.ID != b.series.ID {
		t.Fatalf("race created different schedules: %+v, %+v", a, b)
	}
	series := a.series
	t.Cleanup(func() { clearTournamentSeriesTestData(t, first, series.ID) })
	conflicting := definition
	conflicting.DurationSeconds++
	if _, err := second.CreateTournamentSeries(ctx, winner.AccountID, conflicting); !errors.Is(err, ErrConflict) {
		t.Fatalf("schedule retry changed an immutable definition: %v", err)
	}
	var audits int
	if err := second.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE action = 'create_tournament_series' AND target = ?`,
		series.ID).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("schedule registered %d times: %v", audits, err)
	}
	one := tournamentSeriesTestInstance(t, ctx, second, series, definition.StartsAt)
	if !one.EndsAt.Equal(base.Add(17 * time.Second)) {
		t.Fatalf("incorrect active duration: %+v", one)
	}
	if err := second.enterTournament(ctx, one.ID, winner.AccountID, winner.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("entrant joined before the active period: %v", err)
	}
	at(definition.StartsAt)
	if err := first.settleTournaments(ctx); err != nil {
		t.Fatal(err)
	}
	two := tournamentSeriesTestInstance(t, ctx, second, series, base.Add(35*time.Second))
	if two.ID == one.ID {
		t.Fatal("upcoming period reused the previous instance ID")
	}
	if err := first.enterTournament(ctx, one.ID, winner.AccountID, winner.ID); err != nil {
		t.Fatal(err)
	}
	win := func(occurred time.Time, characters ...string) RoomReward {
		return RoomReward{ID: rand.Text(), Source: "tournament-test", CountWin: true, Mode: definition.Mode, Room: rand.Text(),
			Epoch: 1, Tick: 1, Gold: 5, OccurredAt: occurred, Characters: characters}
	}
	delayed := win(base.Add(10*time.Second), winner.ID)
	at(delayed.OccurredAt)
	if err := first.stageRoomReward(ctx, delayed); err != nil {
		t.Fatal(err)
	}
	at(base.Add(25 * time.Second))
	if err := second.settleTournaments(ctx); err != nil {
		t.Fatal(err)
	}
	if updated := tournamentSeriesTestInstance(t, ctx, first, series, one.StartsAt); updated.SettledAt != nil {
		t.Fatalf("first instance settled while its result was pending: %+v", updated)
	}
	if err := second.ApplyRoomReward(ctx, win(base.Add(25*time.Second), winner.ID)); err != nil {
		t.Fatal(err)
	}
	at(two.StartsAt)
	if err := second.enterTournament(ctx, one.ID, winner.AccountID, winner.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("old instance still accepted entries: %v", err)
	}
	if err := second.enterTournament(ctx, two.ID, challenger.AccountID, challenger.ID); err != nil {
		t.Fatal(err)
	}
	if err := first.ApplyRoomReward(ctx, win(two.StartsAt, winner.ID, challenger.ID)); err != nil {
		t.Fatal(err)
	}
	if err := second.settlePendingRewards(ctx); err != nil {
		t.Fatal(err)
	}
	if err := first.ApplyRoomReward(ctx, delayed); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct{ instance, character string }{{one.ID, winner.ID}, {two.ID, challenger.ID}} {
		entries, err := second.tournamentBoard(ctx, entry.instance)
		if err != nil || len(entries) != 1 || entries[0].Character != entry.character || entries[0].Wins != 1 {
			t.Fatalf("rankings leaked across tournament windows: %+v, %v", entries, err)
		}
	}
	at(two.EndsAt.Add(5 * time.Second))
	settled := make(chan error, 2)
	for _, host := range []*Store{first, second} {
		go func() { settled <- host.settleTournaments(ctx) }()
	}
	for range 2 {
		if err := <-settled; err != nil {
			t.Fatal(err)
		}
	}
	for _, expected := range []struct {
		instance  Tournament
		character Character
		gold      int64
	}{{one, winner, 85}, {two, challenger, 75}} {
		instance := tournamentSeriesTestInstance(t, ctx, first, series, expected.instance.StartsAt)
		assets, err := second.Inventory(ctx, expected.character.AccountID, expected.character.ID)
		if err != nil || instance.Winner != expected.character.ID || instance.SettledAt == nil ||
			assets.Gold != expected.gold || len(assets.Items) != 1 || assets.Items[0] != series.RewardItem {
			t.Fatalf("instance or assets were settled incorrectly: %+v, %+v, %v", instance, assets, err)
		}
	}
	if sdk := os.Getenv("ASTRA_CLIENT_TEST_DLL"); sdk != "" {
		host := httptest.NewServer(newScoreboardHTTPTestAPI(t, second, "tournament-series-sdk", nil))
		defer host.Close()
		command := exec.CommandContext(ctx, "dotnet", sdk, "tournament-series", host.URL, email, password, series.Key, one.ID, two.ID)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("tournament SDK acceptance: %v\n%s", err, output)
		}
	}
	at(base.Add(905 * time.Second))
	if err := first.materializeDueTournamentSeries(ctx); err != nil {
		t.Fatal(err)
	}
	current := tournamentSeriesTestInstance(t, ctx, second, series, base.Add(905*time.Second))
	if err := second.enterTournament(ctx, current.ID, winner.AccountID, winner.ID); err != nil {
		t.Fatalf("latest instance waited for the history backlog: %v", err)
	}
	var remaining time.Time
	if err := second.db.QueryRowContext(ctx, `SELECT next_starts_at FROM tournament_series WHERE id = ?`, series.ID).Scan(&remaining); err != nil ||
		!remaining.Before(current.StartsAt) {
		t.Fatalf("backfill exceeded its per-pass budget: %v %v", remaining, err)
	}
}

func TestMySQLTournamentSeriesCalendarCutoffAndHistory(t *testing.T) {
	first, second := testStore(t), testStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	at := tournamentSeriesTestClock(t, ctx, first, second)
	starts := time.Date(2024, time.January, 31, 23, 0, 0, 0, time.UTC)
	february := time.Date(2024, time.February, 1, 0, 0, 0, 0, time.UTC)
	april := time.Date(2024, time.April, 1, 0, 0, 0, 0, time.UTC)
	end := april.Add(45 * time.Second)
	at(starts)
	operator, _, _ := tournamentSeriesTestCharacter(t, ctx, first, "Calendar operator")
	definition := TournamentSeriesDefinition{Key: "calendar-" + rand.Text(), Mode: "calendar-mode-" + rand.Text(), Name: "Calendar contest",
		StartsAt: starts, EndsAt: &end, DurationSeconds: 2 * 86400, ResetCron: "@monthly", RewardGold: 1}
	series, err := first.CreateTournamentSeries(ctx, operator.AccountID, definition)
	if err != nil || series.ResetCron != "0 0 1 * *" {
		t.Fatalf("invalid monthly schedule: %+v, %v", series, err)
	}
	t.Cleanup(func() { clearTournamentSeriesTestData(t, first, series.ID) })
	if one := tournamentSeriesTestInstance(t, ctx, second, series, starts); !one.EndsAt.Equal(february) {
		t.Fatalf("first duration crossed calendar reset: %+v", one)
	}
	at(end.Add(time.Hour * 24 * 31))
	if err := second.settleTournaments(ctx); err != nil {
		t.Fatal(err)
	}
	page, err := first.TournamentSeriesInstances(ctx, series.Key, nil, 2)
	if err != nil || len(page.Instances) != 2 || !page.Instances[0].StartsAt.Equal(april) || !page.Instances[0].EndsAt.Equal(end) || page.NextBefore == nil {
		t.Fatalf("last calendar instance crossed the series cutoff: %+v %v", page, err)
	}
	older, err := second.TournamentSeriesInstances(ctx, series.Key, page.NextBefore, 2)
	if err != nil || len(older.Instances) != 2 || !older.Instances[0].StartsAt.Equal(february) ||
		!older.Instances[1].StartsAt.Equal(starts) || older.NextBefore != nil {
		t.Fatalf("outage lost an empty monthly instance: %+v %v", older, err)
	}
	for _, instance := range append(page.Instances, older.Instances...) {
		if instance.SettledAt == nil || instance.Winner != "" {
			t.Fatalf("empty instance did not settle correctly: %+v", instance)
		}
	}
	var next *time.Time
	if err := second.db.QueryRowContext(ctx, `SELECT next_starts_at FROM tournament_series WHERE id = ?`, series.ID).Scan(&next); err != nil || next != nil {
		t.Fatalf("expired series still scheduled at %v: %v", next, err)
	}
}

func tournamentSeriesTestClock(t *testing.T, ctx context.Context, hosts ...*Store) func(time.Time) {
	t.Helper()
	for _, host := range hosts {
		host.db.SetMaxOpenConns(1)
		host.db.SetMaxIdleConns(1)
	}
	return func(instant time.Time) {
		t.Helper()
		for _, host := range hosts {
			if _, err := host.db.ExecContext(ctx, "SET timestamp = ?", instant.Unix()); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func tournamentSeriesTestCharacter(t *testing.T, ctx context.Context, store *Store, name string) (Character, string, string) {
	t.Helper()
	email, password := rand.Text()+"@example.test", rand.Text()
	account, err := store.CreateAccount(ctx, email, name, password, Player)
	if err != nil {
		t.Fatal(err)
	}
	character, err := store.CreateCharacter(ctx, account.ID, name, "contest", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	return character, email, password
}

func tournamentSeriesTestInstance(t *testing.T, ctx context.Context, store *Store, series TournamentSeries, when time.Time) Tournament {
	t.Helper()
	instance, err := scanTournament(store.db.QueryRowContext(ctx, `SELECT `+tournamentColumns+`
		FROM tournaments WHERE series_id = ? AND starts_at = ?`, series.ID, when))
	if err != nil || instance.SeriesID != series.ID {
		t.Fatalf("instance %s at %s: %+v, %v", series.Key, when, instance, err)
	}
	return instance
}

func clearTournamentSeriesTestData(t *testing.T, store *Store, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := store.db.ExecContext(ctx, `DELETE FROM tournaments WHERE series_id = ?`, id); err != nil {
		t.Error(err)
	}
	if _, err := store.db.ExecContext(ctx, `DELETE FROM tournament_series WHERE id = ?`, id); err != nil {
		t.Error(err)
	}
}
