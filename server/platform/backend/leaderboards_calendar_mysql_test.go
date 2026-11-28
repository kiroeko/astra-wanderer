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

func TestMySQLScoreboardCalendarBoundariesAndReceipts(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
	defer cancel()
	writer, reader := testStore(t), testStore(t)
	for _, host := range []*Store{writer, reader} {
		host.db.SetMaxOpenConns(1)
		host.db.SetMaxIdleConns(1)
	}
	at := func(now time.Time) {
		t.Helper()
		for _, host := range []*Store{writer, reader} {
			if _, err := host.db.ExecContext(ctx, "SET timestamp = ?", now.Unix()); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Keep the fixture dates before the actual wall clock. Authentication
	// issues session deadlines using real time, independently of this clock.
	created := time.Date(2024, time.January, 31, 23, 59, 58, 0, time.UTC)
	february := time.Date(2024, time.February, 1, 7, 15, 0, 0, time.UTC)
	march := time.Date(2024, time.March, 1, 7, 15, 0, 0, time.UTC)
	december := time.Date(2024, time.December, 1, 7, 15, 0, 0, time.UTC)
	newYear := time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC)
	january := newYear.Add(7*time.Hour + 15*time.Minute)
	at(created)
	email, password := rand.Text()+"@example.test", rand.Text()
	account, err := writer.CreateAccount(ctx, email, "Calendar test", password, Player)
	if err != nil {
		t.Fatal(err)
	}
	character, err := writer.CreateCharacter(ctx, account.ID, "Calendar", "test", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	monthlyDef := ScoreboardDefinition{Key: "monthly-" + rand.Text(), Name: "Monthly", ResetCron: " 15  7\t1 * * ", MaxSubmissions: 1}
	monthly, err := writer.CreateScoreboard(ctx, monthlyDef)
	if err != nil || monthly.ResetCron != "15 7 1 * *" {
		t.Fatalf("timestamped monthly definition: %+v, %v", monthly, err)
	}
	yearlyDef := ScoreboardDefinition{Key: "yearly-" + rand.Text(), Name: "Yearly", ResetCron: "@yearly"}
	yearly, err := writer.CreateScoreboard(ctx, yearlyDef)
	if err != nil || yearly.ResetCron != "0 0 1 1 *" {
		t.Fatalf("yearly definition: %+v, %v", yearly, err)
	}
	yearlyDef.ResetCron = "0 0 1 JAN *"
	if _, err := reader.CreateScoreboard(ctx, yearlyDef); !errors.Is(err, ErrConflict) {
		t.Fatalf("equivalent but different expression replaced immutable configuration: %v", err)
	}
	yearlyDef.ResetCron = " 0 0 1 1 * "
	if same, err := reader.CreateScoreboard(ctx, yearlyDef); err != nil || same.ID != yearly.ID {
		t.Fatalf("normalized expression was not idempotent: %+v, %v", same, err)
	}
	for _, invalid := range []ScoreboardDefinition{
		{Key: monthly.Key + "-mixed", Name: "Mixed", ResetSeconds: 30, ResetCron: "@monthly"},
		{Key: monthly.Key + "-impossible", Name: "Impossible", ResetCron: "0 0 31 FEB *"},
	} {
		if _, err := writer.CreateScoreboard(ctx, invalid); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid definition accepted: %+v, %v", invalid, err)
		}
		if _, err := reader.ScoreboardWindows(ctx, invalid.Key, 0, 1); !errors.Is(err, ErrNotFound) {
			t.Fatalf("invalid definition left data behind: %+v, %v", invalid, err)
		}
	}
	checkWindow := func(host *Store, board Scoreboard, expectedStart, expectedEnd time.Time) uint64 {
		t.Helper()
		window, err := host.CurrentScoreboardWindow(ctx, board.ID)
		if err != nil || window.Closed || !window.StartsAt.Equal(expectedStart) || window.EndsAt == nil || !window.EndsAt.Equal(expectedEnd) {
			t.Fatalf("%s current window %+v, %v, want %s to %s", board.Key, window, err, expectedStart, expectedEnd)
		}
		return window.ID
	}
	initial := checkWindow(writer, monthly, created, february)
	if initial != 1 || checkWindow(reader, yearly, created, newYear) != 1 {
		t.Fatal("calendar first window ID changed")
	}
	firstScore, err := writer.SubmitScoreInWindow(ctx, monthly.ID, character.ID, "calendar.first", initial, 100, 0)
	if err != nil || firstScore.WindowID != 1 || firstScore.Submissions != 1 {
		t.Fatalf("initial receipt: %+v, %v", firstScore, err)
	}
	at(february.Add(-time.Second))
	if checkWindow(reader, monthly, created, february) != initial {
		t.Fatal("window reset before scheduled minute")
	}
	at(february)
	februaryID := checkWindow(reader, monthly, february, march)
	if februaryID <= initial {
		t.Fatal("calendar window failed to advance at scheduled minute")
	}
	if _, err := reader.SubmitScoreInWindow(ctx, monthly.ID, character.ID, "calendar.stale", initial, 110, 0); !errors.Is(err, ErrScoreWindowChanged) {
		t.Fatalf("old month received a new score: %v", err)
	}
	if _, err := reader.DeleteScoreInWindow(ctx, monthly.ID, character.ID, "calendar.stale-delete", initial); !errors.Is(err, ErrScoreWindowChanged) {
		t.Fatalf("closed calendar window allowed a fresh delete: %v", err)
	}
	if next, err := reader.SubmitScoreInWindow(ctx, monthly.ID, character.ID, "calendar.stale", februaryID, 110, 0); err != nil || next.Submissions != 1 {
		t.Fatalf("stale write reserved the key or consumed new-period quota: %+v, %v", next, err)
	}
	at(march.Add(-time.Second))
	if checkWindow(writer, monthly, february, march) != februaryID {
		t.Fatal("leap-day window was abbreviated")
	}
	at(newYear)
	if checkWindow(reader, yearly, newYear, newYear.AddDate(1, 0, 0)) == 1 {
		t.Fatal("yearly board did not roll on New Year UTC")
	}
	decemberID := checkWindow(reader, monthly, december, january)
	at(january)
	current := checkWindow(writer, monthly, january, january.AddDate(0, 1, 0))
	if retry, err := reader.SubmitScoreInWindow(ctx, monthly.ID, character.ID, "calendar.first", initial, 100, 0); err != nil || retry != firstScore {
		t.Fatalf("old receipt changed after crossing a year: %+v, %v", retry, err)
	}
	history, err := reader.ScoreboardWindows(ctx, monthly.Key, 0, 1)
	if err != nil || history.Current.ID != current || len(history.Closed) != 1 || history.Closed[0].ID != decemberID || history.NextBefore != decemberID {
		t.Fatalf("recent calendar history: %+v, %v", history, err)
	}
	older, err := writer.ScoreboardWindows(ctx, monthly.Key, history.NextBefore, 11)
	if err != nil || len(older.Closed) != 11 || older.Closed[0].StartsAt.Month() != time.November ||
		older.Closed[9].ID != februaryID || older.Closed[10].ID != initial || older.NextBefore != 0 {
		t.Fatalf("calendar history omitted empty months or the initial window: %+v, %v", older, err)
	}
	forged := februaryID + 1
	if _, err := reader.ScoreboardWindows(ctx, monthly.Key, forged, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("non-boundary history cursor read as a real window: %v", err)
	}
	if _, err := reader.ScoreboardEntriesInWindow(ctx, monthly.Key, forged, "", 10); !errors.Is(err, ErrNotFound) {
		t.Fatalf("non-boundary minute read as a real window: %v", err)
	}
	if scores, err := writer.ScoreboardEntriesInWindow(ctx, monthly.Key, februaryID, "", 10); err != nil || !scores.Window.Closed ||
		len(scores.Entries) != 1 || scores.Entries[0].Score != 110 {
		t.Fatalf("historical month score: %+v, %v", scores, err)
	}
	if scores, err := reader.ScoreboardEntriesInWindow(ctx, monthly.Key, current, "", 10); err != nil || scores.Window.Closed || len(scores.Entries) != 0 {
		t.Fatalf("closed scores leaked into the next year's current month: %+v, %v", scores, err)
	}
	if sdk := os.Getenv("ASTRA_CLIENT_TEST_DLL"); sdk != "" {
		host := httptest.NewServer(newScoreboardHTTPTestAPI(t, reader, "calendar-sdk", nil))
		defer host.Close()
		command := exec.CommandContext(ctx, "dotnet", sdk, "scoreboard-calendar", host.URL, email, password, monthly.Key)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("calendar SDK acceptance: %v\n%s", err, output)
		}
	}
}
