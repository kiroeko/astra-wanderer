package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestMySQLScoreboardWindowResetHistoryAndQuota(t *testing.T) {
	first, second := testStore(t), testStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	for _, host := range []*Store{first, second} {
		// The independent connections simulate two hosts querying a shared
		// DB wall clock. Only their test sessions override UTC_TIMESTAMP.
		host.db.SetMaxOpenConns(1)
		host.db.SetMaxIdleConns(1)
	}
	at := func(now time.Time) {
		t.Helper()
		for _, host := range []*Store{first, second} {
			if _, err := host.db.ExecContext(ctx, "SET timestamp = ?", now.Unix()); err != nil {
				t.Fatal(err)
			}
			var dbNow time.Time
			if err := host.db.QueryRowContext(ctx, "SELECT UTC_TIMESTAMP(6)").Scan(&dbNow); err != nil || !dbNow.Equal(now) {
				t.Fatalf("test database did not advance to %s: %s, %v", now, dbNow, err)
			}
		}
	}
	boundary := time.Now().UTC().Truncate(10 * time.Second).Add(13 * time.Second)
	started := boundary.Add(-time.Second)
	at(started)
	email, password := rand.Text()+"@example.test", rand.Text()
	account, err := first.CreateAccount(ctx, email, "Window test", password, Player)
	if err != nil {
		t.Fatal(err)
	}
	character := func(name string) string {
		t.Helper()
		created, err := first.CreateCharacter(ctx, account.ID, name, "test", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		return created.ID
	}
	leader, runnerUp, hidden := character("Leader"), character("Runner"), character("Hidden")
	board, err := first.CreateScoreboard(ctx, ScoreboardDefinition{Key: "window-" + rand.Text(), Name: "Window test",
		ResetSeconds: 10, ResetOffsetSeconds: 3, MaxSubmissions: 2})
	if err != nil || !board.CreatedAt.Equal(started) {
		t.Fatalf("created board: %+v, %v", board, err)
	}
	active, err := second.CurrentScoreboardWindow(ctx, board.ID)
	if err != nil || active.ID != 1 || !active.StartsAt.Equal(started) || active.EndsAt == nil || !active.EndsAt.Equal(boundary) {
		t.Fatalf("first truncated UTC window: %+v, %v", active, err)
	}
	submit := func(host *Store, who, key string, window uint64, score int64) ScoreSubmission {
		t.Helper()
		result, err := host.SubmitScoreInWindow(ctx, board.ID, who, key, window, score, 0)
		if err != nil || result.WindowID != window {
			t.Fatalf("submit in window %d: %+v, %v", window, result, err)
		}
		return result
	}
	initial := submit(first, leader, "leader.first", 1, 100)
	if retry := submit(second, leader, "leader.first", 1, 100); retry != initial || retry.Submissions != 1 {
		t.Fatalf("second host incremented a retry attempt: %+v", retry)
	}
	worse := submit(second, leader, "leader.worse", 1, 90)
	if worse.Applied || worse.Score != 100 || worse.Submissions != 2 {
		t.Fatalf("unimproved result did not consume an attempt: %+v", worse)
	}
	if _, err := first.SubmitScoreInWindow(ctx, board.ID, leader, "leader.third", 1, 110, 0); !errors.Is(err, ErrScoreQuotaExceeded) {
		t.Fatalf("quota allowed third score: %v", err)
	}
	submit(first, runnerUp, "runner.first", 1, 75)
	submit(first, hidden, "hidden.first", 1, 30)
	submit(second, hidden, "hidden.second", 1, 20)
	if removed, err := second.DeleteScoreInWindow(ctx, board.ID, hidden, "hidden.remove", 1); err != nil || !removed {
		t.Fatalf("remove score: %v, %v", removed, err)
	}
	if _, err := first.SubmitScoreInWindow(ctx, board.ID, hidden, "hidden.reset-quota", 1, 50, 0); !errors.Is(err, ErrScoreQuotaExceeded) {
		t.Fatalf("deletion reopened its submission quota: %v", err)
	}
	top, err := first.ScoreboardEntries(ctx, board.Key, "", 1)
	if err != nil || len(top.Entries) != 1 || top.Entries[0].Character != leader || top.Entries[0].Submissions != 2 || top.Next == "" {
		t.Fatalf("first window's top score: %+v, %v", top, err)
	}

	at(boundary)
	active, err = second.CurrentScoreboardWindow(ctx, board.ID)
	if err != nil || active.ID != 2 || active.Closed || !active.StartsAt.Equal(boundary) {
		t.Fatalf("new window at exact boundary: %+v, %v", active, err)
	}
	if retry := submit(first, leader, "leader.first", 1, 100); retry != initial {
		t.Fatalf("accepted retry changed after a reset: %+v", retry)
	}
	if _, err := second.SubmitScoreInWindow(ctx, board.ID, leader, "leader.first", 2, 100, 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("a prior request key entered the new window: %v", err)
	}
	if _, err := second.SubmitScoreInWindow(ctx, board.ID, runnerUp, "runner.late", 1, 200, 0); !errors.Is(err, ErrScoreWindowChanged) {
		t.Fatalf("new late submission entered closed window: %v", err)
	}
	if _, err := second.DeleteScoreInWindow(ctx, board.ID, leader, "leader.late-delete", 1); !errors.Is(err, ErrScoreWindowChanged) {
		t.Fatalf("fresh delete changed closed history: %v", err)
	}
	history, err := second.ScoreboardEntries(ctx, board.Key, top.Next, 1)
	if err != nil || history.Window.ID != 1 || !history.Window.Closed || len(history.Entries) != 1 ||
		history.Entries[0].Character != runnerUp || history.Entries[0].Rank != 2 || history.Next != "" {
		t.Fatalf("old cursor crossed a window: %+v, %v", history, err)
	}
	if _, err := first.ScoreboardEntriesInWindow(ctx, board.Key, 2, top.Next, 1); !errors.Is(err, ErrInvalid) {
		t.Fatalf("mismatched cursor accepted a requested window: %v", err)
	}
	next := submit(second, leader, "leader.current", 2, 70)
	if !next.Applied || next.Score != 70 || next.Submissions != 1 {
		t.Fatalf("new window carried over scores or quota: %+v", next)
	}
	around, err := first.ScoreboardAroundInWindow(ctx, board.Key, leader, 1, 2)
	if err != nil || len(around.Entries) != 2 || around.Entries[0].Score != 100 || !around.Window.Closed {
		t.Fatalf("closed-window ranks changed: %+v, %v", around, err)
	}
	if removed, err := first.DeleteScoreInWindow(ctx, board.ID, hidden, "hidden.remove", 1); err != nil || !removed {
		t.Fatalf("accepted delete cannot replay after reset: %v, %v", removed, err)
	}

	at(boundary.Add(20 * time.Second))
	windows, err := first.ScoreboardWindows(ctx, board.Key, 0, 1)
	if err != nil || windows.Current.ID != 4 || len(windows.Closed) != 1 || windows.Closed[0].ID != 3 || windows.NextBefore != 3 {
		t.Fatalf("missed windows were not closed: %+v, %v", windows, err)
	}
	previous, err := second.ScoreboardWindows(ctx, board.Key, windows.NextBefore, 2)
	if err != nil || len(previous.Closed) != 2 || previous.Closed[0].ID != 2 || previous.Closed[1].ID != 1 || previous.NextBefore != 0 {
		t.Fatalf("history pagination skipped earlier windows: %+v, %v", previous, err)
	}
	empty, err := second.ScoreboardEntriesInWindow(ctx, board.Key, 3, "", 2)
	if err != nil || !empty.Window.Closed || len(empty.Entries) != 0 {
		t.Fatalf("inactive window was not represented: %+v, %v", empty, err)
	}

	session, err := first.Login(ctx, email, password)
	if err != nil {
		t.Fatal(err)
	}
	entrance := httptest.NewServer(newScoreboardHTTPTestAPI(t, first, "window-entrance", nil))
	defer entrance.Close()
	worker := httptest.NewServer(newScoreboardHTTPTestAPI(t, second, "window-worker", nil))
	defer worker.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, worker.URL+"/v1/scoreboards/"+board.Key+"/windows?limit=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+session.AccessToken)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var hostedHistory ScoreboardWindowsPage
	err = json.NewDecoder(response.Body).Decode(&hostedHistory)
	if err != nil || response.StatusCode != http.StatusOK || hostedHistory.Current.ID != 4 ||
		len(hostedHistory.Closed) != 1 || hostedHistory.NextBefore != 3 {
		t.Fatalf("host history response HTTP %d: %+v, %v", response.StatusCode, hostedHistory, err)
	}
	if sdk := os.Getenv("ASTRA_CLIENT_TEST_DLL"); sdk != "" {
		command := exec.CommandContext(ctx, "dotnet", sdk, "scoreboard-window", entrance.URL, worker.URL, email, password,
			board.Key, leader, runnerUp)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("scoreboard SDK acceptance: %v\n%s", err, output)
		}
	}
}
