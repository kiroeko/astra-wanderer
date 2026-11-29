package backend

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	scoreboardhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
)

func TestPostgresOperatorScoreboardCorrections(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	at := testPostgresRankClock(t, ctx, store, peer)
	boundary := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	at(boundary.Add(-time.Second))
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	reader := roomTestSession(t, ctx, store, Operator, "operator")
	player := roomTestSession(t, ctx, store, Player, "game")
	first, second := operatorScoreboardTestAPI(t, store), operatorScoreboardTestAPI(t, peer)
	request := func(host *API, who Session, method, path, key, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+who.AccessToken)
		if key != "" {
			r.Header.Set("Idempotency-Key", key)
		}
		w := httptest.NewRecorder()
		host.ServeHTTP(w, r)
		return w
	}
	check := func(w *httptest.ResponseRecorder, want int, out any) {
		t.Helper()
		if w.Code != want {
			t.Fatalf("HTTP %d, want %d: %s", w.Code, want, w.Body)
		}
		if out != nil {
			if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
				t.Fatal(err)
			}
		}
	}
	character := func(name string) string {
		t.Helper()
		made, err := store.CreateCharacter(ctx, player.ID, name, "rank", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		return made.ID
	}
	const base = "/v1/admin/scoreboards"
	key := "operator-rank-" + rand.Text()
	definition := fmt.Sprintf(`{"key":%q,"name":" Operator scoreboard ","reset_seconds":3600,"max_submissions":2,"reason":" Register test board "}`, key)
	check(request(first, reader, "POST", base, "create", definition), 403, nil)
	check(request(first, admin, "POST", base, "", definition), 400, nil)
	var board, replay scoreboards.Board
	check(request(first, admin, "POST", base, "create", definition), 200, &board)
	check(request(second, admin, "POST", base, "create", strings.Replace(definition, `" Operator scoreboard "`, `"Operator scoreboard"`, 1)), 200, &replay)
	if !scoreboards.ValidID(board.ID) || replay != board || board.Name != "Operator scoreboard" {
		t.Fatalf("create and cross-node replay: board=%+v replay=%+v", board, replay)
	}
	check(request(second, admin, "POST", base, "create", strings.Replace(definition, "Register test board", "Change purpose", 1)), 409, nil)
	check(request(second, admin, "POST", base, "duplicate", definition), 409, nil)
	check(request(second, player, "GET", base, "", ""), 403, nil)
	var directory scoreboards.Directory
	check(request(second, reader, "GET", base+"?limit=100", "", ""), 200, &directory)
	if len(directory.Boards) == 0 {
		t.Fatal("operator directory has no scoreboards")
	}

	leader, runner := character("Leader"), character("Runner")
	for i, id := range []string{leader, runner} {
		if _, err := store.Scoreboards.SubmitInWindow(ctx, board.ID, id, "initial-"+id, 1, int64(20-i*10), 0); err != nil {
			t.Fatal(err)
		}
	}
	window := func() scoreboards.WindowsPage {
		t.Helper()
		var data scoreboards.WindowsPage
		check(request(second, reader, "GET", base+"/"+key+"/windows", "", ""), 200, &data)
		return data
	}
	if got := window(); got.Current.ID != 1 || len(got.Closed) != 0 {
		t.Fatalf("window before reset: %+v", got)
	}
	if err := store.Scoreboards.RegisterResetListener(ctx, board.ID, "operator-rank-test"); err != nil {
		t.Fatal(err)
	}
	var page scoreboardhttp.OperatorPage
	check(request(second, reader, "GET", base+"/"+key+"?window=1&limit=1", "", ""), 200, &page)
	if len(page.Entries) != 1 || page.Next == "" || page.Entries[0].ParticipantID != leader || page.Entries[0].Revision == "" {
		t.Fatalf("first operator page: %+v", page)
	}
	var secondPage scoreboardhttp.OperatorPage
	check(request(second, reader, "GET", base+"/"+key+"?after="+url.QueryEscape(page.Next), "", ""), 200, &secondPage)
	if len(secondPage.Entries) != 1 || secondPage.Entries[0].ParticipantID != runner || secondPage.Entries[0].Rank != 2 || secondPage.Next != "" {
		t.Fatalf("second operator page: %+v", secondPage)
	}
	entry := func(id string, window uint64) scoreboardhttp.OperatorEntry {
		t.Helper()
		var detail scoreboardhttp.OperatorPage
		path := fmt.Sprintf("%s/%s?window=%d&participant_id=%s", base, key, window, id)
		check(request(second, reader, "GET", path, "", ""), 200, &detail)
		if len(detail.Entries) != 1 || detail.Entries[0].ParticipantID != id {
			t.Fatalf("operator lookup: %+v", detail)
		}
		return detail.Entries[0]
	}
	path := base + "/" + board.ID + "/entries/" + runner
	update := func(revision string) string {
		return fmt.Sprintf(`{"window_id":1,"revision":%q,"score":30,"secondary_score":5,"reason":"Verify finish"}`, revision)
	}
	stale := secondPage.Entries[0].Revision
	// A worse attempt leaves the visible score alone but changes its quota and revision.
	if submission, err := peer.Scoreboards.SubmitInWindow(ctx, board.ID, runner, "worse", 1, 0, 0); err != nil || submission.Applied {
		t.Fatalf("worse attempt: %+v (%v)", submission, err)
	}
	check(request(first, admin, "PUT", path, "stale", update(stale)), 409, nil)
	current := entry(runner, 1)
	check(request(first, reader, "PUT", path, "correct", update(current.Revision)), 403, nil)
	check(request(first, admin, "PUT", path, "missing-window", strings.Replace(update(current.Revision), `"window_id":1,`, "", 1)), 400, nil)
	check(request(first, admin, "PUT", path, "correct", update(current.Revision)), 204, nil)
	check(request(second, admin, "PUT", path, "correct", update(current.Revision)), 204, nil)
	check(request(second, admin, "PUT", path, "new-correction", update(current.Revision)), 409, nil)
	corrected := entry(runner, 1)
	if corrected.Score != 30 || corrected.Secondary != 5 || corrected.Rank != 1 || corrected.Submissions != 2 || corrected.Revision == current.Revision {
		t.Fatalf("corrected record: %+v", corrected)
	}
	remove := fmt.Sprintf(`{"window_id":1,"revision":%q,"reason":"Remove invalid result"}`, corrected.Revision)
	check(request(first, admin, "DELETE", path, "remove-entry", remove), 204, nil)
	var missing scoreboardhttp.OperatorPage
	check(request(second, reader, "GET", base+"/"+key+"?participant_id="+runner, "", ""), 200, &missing)
	if missing.Board.ID != board.ID || missing.Window.ID != 1 || missing.Entries == nil || len(missing.Entries) != 0 {
		t.Fatalf("lookup for hidden entry: %+v", missing)
	}
	check(request(second, reader, "GET", base+"/"+key+"?window=99&participant_id="+runner, "", ""), 404, nil)
	check(request(second, reader, "GET", base+"/missing-"+key+"?participant_id="+runner, "", ""), 404, nil)
	if _, err := peer.Scoreboards.SubmitInWindow(ctx, board.ID, runner, "after-removal", 1, 30, 0); !errors.Is(err, scoreboards.ErrQuotaExceeded) {
		t.Fatalf("entry removal affected attempt quota: %v", err)
	}

	leaderEntry := entry(leader, 1)
	at(boundary)
	if got := window(); got.Current.ID != 2 || len(got.Closed) != 1 || !got.Closed[0].Closed {
		t.Fatalf("window after reset: %+v", got)
	}
	leaderPath := base + "/" + board.ID + "/entries/" + leader
	check(request(first, admin, "PUT", leaderPath, "late-correction", update(leaderEntry.Revision)), 409, nil)
	check(request(first, admin, "DELETE", leaderPath, "late-removal", fmt.Sprintf(`{"window_id":1,"revision":%q,"reason":"Too late"}`, leaderEntry.Revision)), 409, nil)
	check(request(second, admin, "DELETE", path, "remove-entry", remove), 204, nil)
	if got := entry(leader, 1); got.Score != 20 || got.Revision != leaderEntry.Revision {
		t.Fatalf("closed record changed: %+v", got)
	}

	deletePath := base + "/" + board.ID
	const retirement = `{"reason":"Retire scoreboard"}`
	check(request(first, reader, "DELETE", deletePath, "retire", retirement), 403, nil)
	check(request(first, admin, "DELETE", deletePath, "retire", retirement), 204, nil)
	var counts int
	if err := peer.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM scoreboard_entries WHERE board_id = $1) +
		(SELECT COUNT(*) FROM scoreboard_reset_listeners WHERE board_id = $1)`, board.ID).Scan(&counts); err != nil || counts != 0 {
		t.Fatalf("retired scoreboard still has entries or listeners: %d (%v)", counts, err)
	}
	var replacement scoreboards.Board
	check(request(second, admin, "POST", base, "recreate", definition), 200, &replacement)
	check(request(second, admin, "DELETE", deletePath, "retire", retirement), 204, nil)
	check(request(second, admin, "DELETE", deletePath, "stale-retirement", retirement), 404, nil)
	if got := window(); got.Board.ID != replacement.ID || replacement.ID == board.ID {
		t.Fatalf("old operation touched replacement scoreboard: %+v", got.Board)
	}
	if err := peer.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE actor_id = $1 AND outcome = 'success'
		AND action IN ('create_scoreboard', 'correct_scoreboard_entry', 'delete_scoreboard_entry', 'delete_scoreboard')
		AND details->>'reason' <> '' AND details->>'request_key' <> ''`, admin.ID).Scan(&counts); err != nil || counts != 5 {
		t.Fatalf("audits for committed mutations: %d, want 5 (%v)", counts, err)
	}
}

func operatorScoreboardTestAPI(t *testing.T, store *Store) *API {
	t.Helper()
	api, err := NewAPI(store, &Rooms{}, APIOptions{Templates: []CharacterTemplate{
		{Key: "idle", Name: "Idle", Initial: json.RawMessage(`{}`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return api
}
