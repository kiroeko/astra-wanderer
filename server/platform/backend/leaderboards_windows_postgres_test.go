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

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresScoreboardWindowResetHistoryAndQuota(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	at := testPostgresRankClock(t, ctx, first, second)
	boundary := time.Now().UTC().Truncate(10 * time.Second).Add(13 * time.Second)
	started := boundary.Add(-time.Second)
	at(started)
	username, password := rand.Text(), rand.Text()
	account, err := first.CreateAccount(ctx, identity.PasswordRegistration{Username: username, DisplayName: "Window test", Password: password}, Player)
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
	board, err := first.Scoreboards.Create(ctx, scoreboards.Definition{Key: "window-" + rand.Text(), Name: "Window test",
		ResetSeconds: 10, ResetOffsetSeconds: 3, MaxSubmissions: 2})
	if err != nil || !board.CreatedAt.Equal(started) {
		t.Fatalf("created board: %+v, %v", board, err)
	}
	active, err := second.Scoreboards.CurrentWindow(ctx, board.ID)
	if err != nil || active.ID != 1 || !active.StartsAt.Equal(started) || active.EndsAt == nil || !active.EndsAt.Equal(boundary) {
		t.Fatalf("first truncated UTC window: %+v, %v", active, err)
	}
	submit := func(host *Store, who, key string, window uint64, score int64) scoreboards.Submission {
		t.Helper()
		result, err := host.Scoreboards.SubmitInWindow(ctx, board.ID, who, key, window, score, 0)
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
	if _, err := first.Scoreboards.SubmitInWindow(ctx, board.ID, leader, "leader.third", 1, 110, 0); !errors.Is(err, scoreboards.ErrQuotaExceeded) {
		t.Fatalf("quota allowed third score: %v", err)
	}
	submit(first, runnerUp, "runner.first", 1, 75)
	submit(first, hidden, "hidden.first", 1, 30)
	submit(second, hidden, "hidden.second", 1, 20)
	if removed, err := second.Scoreboards.DeleteEntryInWindow(ctx, board.ID, hidden, "hidden.remove", 1); err != nil || !removed {
		t.Fatalf("remove score: %v, %v", removed, err)
	}
	if _, err := first.Scoreboards.SubmitInWindow(ctx, board.ID, hidden, "hidden.reset-quota", 1, 50, 0); !errors.Is(err, scoreboards.ErrQuotaExceeded) {
		t.Fatalf("deletion reopened its submission quota: %v", err)
	}
	top, err := first.Scoreboards.Entries(ctx, board.Key, nil, "", 1)
	if err != nil || len(top.Entries) != 1 || top.Entries[0].ParticipantID != leader || top.Entries[0].Submissions != 2 || top.Next == "" {
		t.Fatalf("first window's top score: %+v, %v", top, err)
	}

	at(boundary)
	active, err = second.Scoreboards.CurrentWindow(ctx, board.ID)
	if err != nil || active.ID != 2 || active.Closed || !active.StartsAt.Equal(boundary) {
		t.Fatalf("new window at exact boundary: %+v, %v", active, err)
	}
	if retry := submit(first, leader, "leader.first", 1, 100); retry != initial {
		t.Fatalf("accepted retry changed after a reset: %+v", retry)
	}
	if _, err := second.Scoreboards.SubmitInWindow(ctx, board.ID, leader, "leader.first", 2, 100, 0); !errors.Is(err, scoreboards.ErrConflict) {
		t.Fatalf("a prior request key entered the new window: %v", err)
	}
	if _, err := second.Scoreboards.SubmitInWindow(ctx, board.ID, runnerUp, "runner.late", 1, 200, 0); !errors.Is(err, scoreboards.ErrWindowChanged) {
		t.Fatalf("new late submission entered closed window: %v", err)
	}
	if _, err := second.Scoreboards.DeleteEntryInWindow(ctx, board.ID, leader, "leader.late-delete", 1); !errors.Is(err, scoreboards.ErrWindowChanged) {
		t.Fatalf("fresh delete changed closed history: %v", err)
	}
	history, err := second.Scoreboards.Entries(ctx, board.Key, nil, top.Next, 1)
	if err != nil || history.Window.ID != 1 || !history.Window.Closed || len(history.Entries) != 1 ||
		history.Entries[0].ParticipantID != runnerUp || history.Entries[0].Rank != 2 || history.Next != "" {
		t.Fatalf("old cursor crossed a window: %+v, %v", history, err)
	}
	if _, err := first.Scoreboards.Entries(ctx, board.Key, new(uint64(2)), top.Next, 1); !errors.Is(err, scoreboards.ErrInvalid) {
		t.Fatalf("mismatched cursor accepted a requested window: %v", err)
	}
	next := submit(second, leader, "leader.current", 2, 70)
	if !next.Applied || next.Score != 70 || next.Submissions != 1 {
		t.Fatalf("new window carried over scores or quota: %+v", next)
	}
	around, err := first.Scoreboards.Around(ctx, board.Key, leader, new(uint64(1)), 2)
	if err != nil || len(around.Entries) != 2 || around.Entries[0].Score != 100 || !around.Window.Closed {
		t.Fatalf("closed-window ranks changed: %+v, %v", around, err)
	}
	if removed, err := first.Scoreboards.DeleteEntryInWindow(ctx, board.ID, hidden, "hidden.remove", 1); err != nil || !removed {
		t.Fatalf("accepted delete cannot replay after reset: %v, %v", removed, err)
	}

	at(boundary.Add(20 * time.Second))
	windows, err := first.Scoreboards.Windows(ctx, board.Key, 0, 1)
	if err != nil || windows.Current.ID != 4 || len(windows.Closed) != 1 || windows.Closed[0].ID != 3 || windows.NextBefore != 3 {
		t.Fatalf("missed windows were not closed: %+v, %v", windows, err)
	}
	previous, err := second.Scoreboards.Windows(ctx, board.Key, windows.NextBefore, 2)
	if err != nil || len(previous.Closed) != 2 || previous.Closed[0].ID != 2 || previous.Closed[1].ID != 1 || previous.NextBefore != 0 {
		t.Fatalf("history pagination skipped earlier windows: %+v, %v", previous, err)
	}
	empty, err := second.Scoreboards.Entries(ctx, board.Key, new(uint64(3)), "", 2)
	if err != nil || !empty.Window.Closed || len(empty.Entries) != 0 {
		t.Fatalf("inactive window was not represented: %+v, %v", empty, err)
	}

	session, err := first.Login(ctx, username, password)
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
	var hostedHistory scoreboards.WindowsPage
	err = json.NewDecoder(response.Body).Decode(&hostedHistory)
	if err != nil || response.StatusCode != http.StatusOK || hostedHistory.Current.ID != 4 ||
		len(hostedHistory.Closed) != 1 || hostedHistory.NextBefore != 3 {
		t.Fatalf("host history response HTTP %d: %+v, %v", response.StatusCode, hostedHistory, err)
	}
	if sdk := os.Getenv("ASTRA_CLIENT_TEST_DLL"); sdk != "" {
		command := exec.CommandContext(ctx, "dotnet", sdk, "scoreboard-window", entrance.URL, worker.URL, username, password,
			board.Key, leader, runnerUp)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("scoreboard SDK acceptance: %v\n%s", err, output)
		}
	}
}
