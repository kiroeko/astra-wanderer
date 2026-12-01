package backend

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/seasons"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresPublicRankLookupAcrossHosts(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	viewer := roomTestSession(t, ctx, first, Player, "game")
	mode := "rank-lookup-" + rand.Text()
	hosts := make([]*httptest.Server, 0, 2)
	for index, store := range []*Store{first, second} {
		api := newScoreboardHTTPTestAPI(t, store, fmt.Sprintf("lookup-%d", index), nil)
		api.rooms.modes[mode] = api.rooms.modes["idle"]
		host := httptest.NewServer(api)
		t.Cleanup(host.Close)
		hosts = append(hosts, host)
	}
	players := make([]string, 4)
	for i := range players {
		player, _, _ := tournamentSeriesTestCharacter(t, ctx, first, fmt.Sprintf("Lookup %d", i))
		players[i] = player.ID
	}
	slices.Sort(players)
	start := time.Now().Add(time.Minute)
	season, err := seasons.Create(ctx, first.db, mode, "Rank lookup season", start, start.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for i, wins := range []int64{20, 12, 12, 7} {
		if _, err := first.db.ExecContext(ctx, `INSERT INTO leaderboard_scores (mode_key, season_id, character_id, wins)
			VALUES ($1, '', $3, $4), ($1, $2, $3, $5)`, mode, season.ID, players[i], wins, 100-wins); err != nil {
			t.Fatal(err)
		}
	}
	input := fmt.Sprintf(`{"character_ids":[%q,%q,%q,%q]}`, players[3], players[2], players[2], rand.Text())
	path := "/v1/leaderboards/" + mode + "/lookup"
	var lifetime, period LeaderboardPage
	roomTestRequest(t, ctx, hosts[0], http.MethodPost, path, viewer.AccessToken, input, http.StatusOK, &lifetime)
	roomTestRequest(t, ctx, hosts[1], http.MethodPost, path+"?season="+season.ID, viewer.AccessToken, input, http.StatusOK, &period)
	if len(lifetime.Entries) != 2 || lifetime.Entries[0].Character != players[2] || lifetime.Entries[0].Rank != 3 ||
		lifetime.Entries[1].Character != players[3] || lifetime.Entries[1].Rank != 4 || lifetime.Next != "" ||
		len(period.Entries) != 2 || period.Entries[0].Character != players[3] || period.Entries[0].Rank != 1 ||
		period.Entries[1].Character != players[2] || period.Entries[1].Rank != 3 {
		t.Fatalf("sparse results changed absolute positions or board scope: lifetime=%+v season=%+v", lifetime, period)
	}
	roomTestRequest(t, ctx, hosts[1], http.MethodPost, path+"?season=missing", viewer.AccessToken, input, http.StatusNotFound, nil)
	roomTestRequest(t, ctx, hosts[1], http.MethodPost, path, "", input, http.StatusUnauthorized, nil)
	for _, invalid := range []string{`{"character_ids":[]}`, `{"character_ids":["invalid id"]}`} {
		roomTestRequest(t, ctx, hosts[1], http.MethodPost, path, viewer.AccessToken, invalid, http.StatusBadRequest, nil)
	}
	oversize, err := json.Marshal(rankLookupInput{Characters: make([]string, maxRankLookupCharacters+1)})
	if err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, hosts[1], http.MethodPost, path, viewer.AccessToken, string(oversize), http.StatusBadRequest, nil)
	for _, order := range []scoring.Order{scoring.Ascending, scoring.Descending} {
		board, err := first.Scoreboards.Create(ctx, scoreboards.Definition{Key: "lookup-" + rand.Text(), Name: "Lookup ranks", Order: order, Rule: scoring.Replace})
		if err != nil {
			t.Fatal(err)
		}
		for index, score := range []int64{scoring.MaxScore, 20, 20, -1} {
			if _, err := first.Scoreboards.Submit(ctx, board.ID, players[index], "lookup-"+players[index], score, int64(index%2)); err != nil {
				t.Fatal(err)
			}
		}
		full, err := first.Scoreboards.Entries(ctx, board.Key, nil, "", 50)
		if err != nil {
			t.Fatal(err)
		}
		want := make([]scoreboards.Entry, 0, 2)
		for _, row := range full.Entries {
			if row.ParticipantID == players[3] || row.ParticipantID == players[2] {
				row.Revision = 0
				want = append(want, row)
			}
		}
		var found scoreboards.Page
		path := "/v1/scoreboards/" + board.Key + "/lookup?window=0"
		roomTestRequest(t, ctx, hosts[1], http.MethodPost, path, viewer.AccessToken, strings.Replace(input, "character_ids", "participant_ids", 1), http.StatusOK, &found)
		if found.Board.ID != board.ID || found.Window.ID != full.Window.ID || !slices.Equal(found.Entries, want) || found.Next != "" {
			t.Fatalf("unexpected batch score lookup: %+v, wanted %+v", found, want)
		}
	}
}

func TestPostgresScoreboardPagingTiesAndAuthorityDeletion(t *testing.T) {
	store := testPostgresStore(t)
	ctx := t.Context()
	username, password := rand.Text(), rand.Text()
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: username, DisplayName: "Rank test", Password: password}, Player)
	if err != nil {
		t.Fatal(err)
	}
	entries := []struct {
		name      string
		score     int64
		secondary int64
		id        string
	}{
		{name: "A", score: 10, secondary: 3},
		{name: "B", score: 10, secondary: 3},
		{name: "C", score: 10, secondary: 5},
		{name: "D", score: 9, secondary: 9},
		{name: "E", score: -5, secondary: 100},
	}
	for i := range entries {
		character, err := store.CreateCharacter(ctx, account.ID, entries[i].name, "test", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		entries[i].id = character.ID
	}
	ties := []string{entries[0].id, entries[1].id}
	slices.Sort(ties)
	for _, order := range []scoring.Order{scoring.Ascending, scoring.Descending} {
		t.Run(string(order), func(t *testing.T) {
			definition := scoreboards.Definition{Key: "rank-" + rand.Text(), Name: "Rank test", Order: order, Rule: scoring.Replace}
			board, err := store.Scoreboards.Create(ctx, definition)
			if err != nil {
				t.Fatal(err)
			}
			duplicate, err := store.Scoreboards.Create(ctx, definition)
			if err != nil || duplicate != board {
				t.Fatalf("same definition changed board identity: %+v, %v", duplicate, err)
			}
			changed := definition
			changed.Name = "Different"
			if _, err := store.Scoreboards.Create(ctx, changed); !errors.Is(err, scoreboards.ErrConflict) {
				t.Fatalf("existing definition was overwritten: %v", err)
			}
			for _, entry := range entries {
				if _, err := store.Scoreboards.Submit(ctx, board.ID, entry.id, "initial."+entry.name, entry.score, entry.secondary); err != nil {
					t.Fatal(err)
				}
			}
			wanted := []string{entries[2].id, ties[0], ties[1], entries[3].id, entries[4].id}
			if order == scoring.Ascending {
				wanted = []string{entries[4].id, entries[3].id, ties[0], ties[1], entries[2].id}
			}
			var actual []string
			var cursor, firstCursor string
			for range 3 {
				page, err := store.Scoreboards.Entries(ctx, board.Key, nil, cursor, 2)
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range page.Entries {
					actual = append(actual, row.ParticipantID)
					if row.Rank != uint64(len(actual)) {
						t.Fatalf("wrong absolute rank: %+v", row)
					}
				}
				cursor = page.Next
				if firstCursor == "" {
					firstCursor = cursor
				}
			}
			if !slices.Equal(actual, wanted) || cursor != "" || firstCursor == "" {
				t.Fatalf("unexpected pagination order: %v, want %v (last cursor %q)", actual, wanted, cursor)
			}
			for _, position := range []int{0, 2, 4} {
				window, err := store.Scoreboards.Around(ctx, board.Key, wanted[position], nil, 3)
				if err != nil || len(window.Entries) != 3 {
					t.Fatalf("score window at %d: %+v, %v", position, window, err)
				}
				first := max(0, min(position-1, len(wanted)-3))
				for i, row := range window.Entries {
					if row.ParticipantID != wanted[first+i] || row.Rank != uint64(first+i+1) {
						t.Fatalf("wrong window at %d: %+v", position, window.Entries)
					}
				}
			}
			checkPostgresScoreboardHTTP(t, store, username, password, board, wanted[0])
			removed, err := store.Scoreboards.DeleteEntry(ctx, board.ID, wanted[0], "remove.first")
			if err != nil || !removed {
				t.Fatalf("remove score: %v, %v", removed, err)
			}
			page, err := store.Scoreboards.Entries(ctx, board.Key, nil, "", 10)
			if err != nil || len(page.Entries) != 4 || page.Entries[0].ParticipantID != wanted[1] || page.Entries[0].Rank != 1 {
				t.Fatalf("deletion did not rerank the survivors: %+v, %v", page, err)
			}
			if _, err := store.Scoreboards.Submit(ctx, board.ID, wanted[0], "resubmit", 42, 18); err != nil {
				t.Fatal(err)
			}
			if removed, err := store.Scoreboards.DeleteEntry(ctx, board.ID, wanted[0], "remove.first"); err != nil || !removed {
				t.Fatalf("replay did not return original remove receipt: %v, %v", removed, err)
			}
			if _, err := store.Scoreboards.Around(ctx, board.Key, wanted[0], nil, 1); err != nil {
				t.Fatalf("replaying the deletion erased a later entry: %v", err)
			}
			if err := store.Scoreboards.Delete(ctx, board.ID); err != nil {
				t.Fatal(err)
			}
			recreated, err := store.Scoreboards.Create(ctx, definition)
			if err != nil || recreated.ID == board.ID {
				t.Fatalf("board recreation reused an instance: %+v, %v", recreated, err)
			}
			if _, err := store.Scoreboards.Submit(ctx, board.ID, wanted[0], "resubmit", 42, 18); !errors.Is(err, scoreboards.ErrNotFound) {
				t.Fatalf("old submission reached the replacement board: %v", err)
			}
			if _, err := store.Scoreboards.Entries(ctx, board.Key, nil, firstCursor, 2); !errors.Is(err, scoreboards.ErrInvalid) {
				t.Fatalf("old pagination cursor reached the replacement board: %v", err)
			}
		})
	}
}

func checkPostgresScoreboardHTTP(t *testing.T, store *Store, username, password string, board scoreboards.Board, first string) {
	t.Helper()
	ctx := t.Context()
	session, err := store.Login(ctx, username, password)
	if err != nil {
		t.Fatal(err)
	}
	api := newScoreboardHTTPTestAPI(t, store, "board", nil)
	send := func(method, path, token string, status int) []byte {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, method, path, nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: HTTP %d, want %d: %s", method, path, w.Code, status, w.Body)
		}
		return w.Body.Bytes()
	}
	path := "/v1/scoreboards/" + board.Key
	send(http.MethodGet, path, "", http.StatusUnauthorized)
	send(http.MethodPost, path, session.AccessToken, http.StatusMethodNotAllowed)
	var result scoreboards.Page
	if err := json.Unmarshal(send(http.MethodGet, path+"/around/"+first+"?limit=1", session.AccessToken, http.StatusOK), &result); err != nil ||
		result.Board.ID != board.ID || len(result.Entries) != 1 || result.Entries[0].ParticipantID != first || result.Entries[0].Rank != 1 {
		t.Fatalf("invalid scoreboard HTTP response: %+v, %v", result, err)
	}
	var directory scoreboards.Directory
	if err := json.Unmarshal(send(http.MethodGet, "/v1/scoreboards?limit=100", session.AccessToken, http.StatusOK), &directory); err != nil ||
		!slices.Contains(directory.Boards, board) {
		t.Fatalf("board missing from public directory: %+v, %v", directory, err)
	}
}

func newScoreboardHTTPTestAPI(t *testing.T, store *Store, host string, resets *scoreboards.ResetDispatcher) *API {
	t.Helper()
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true
	network, err := netcode.NewServer(idleTransport{}, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { network.Close() })
	rooms, err := NewRooms(network, roomdirectory.Node{ID: host, API: "http://127.0.0.1:7080", UDP: "127.0.0.1:7000"},
		[]Mode{{Key: "idle", Options: netcode.RoomOptions{Config: netcode.DefaultRoomConfig(),
			NewWorld: func([]byte) (netcode.World, error) { return idleWorld{}, nil }}}})
	if err != nil {
		t.Fatal(err)
	}
	api, err := NewAPI(store, rooms, APIOptions{
		Templates:        []CharacterTemplate{{Key: "idle", Name: "Idle", Initial: json.RawMessage(`{}`)}},
		ScoreboardResets: resets,
	})
	if err != nil {
		t.Fatal(err)
	}
	return api
}

func TestPostgresScoreboardRulesAndConcurrentRetry(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), DisplayName: "Score test", Password: rand.Text()}, Player)
	if err != nil {
		t.Fatal(err)
	}
	character, err := store.CreateCharacter(ctx, account.ID, "Score", "test", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	boardFor := func(order scoring.Order, rule scoring.Rule) scoreboards.Board {
		t.Helper()
		board, err := store.Scoreboards.Create(ctx, scoreboards.Definition{Key: "score-" + rand.Text(), Name: "Scoring", Order: order, Rule: rule})
		if err != nil {
			t.Fatal(err)
		}
		return board
	}
	score := func(target *Store, board scoreboards.Board, key string, primary, secondary int64) (scoreboards.Submission, error) {
		return target.Scoreboards.Submit(ctx, board.ID, character.ID, key, primary, secondary)
	}
	replace := boardFor(scoring.Descending, scoring.Replace)
	if _, err := score(store, replace, "first", 20, 5); err != nil {
		t.Fatal(err)
	}
	if got, err := score(store, replace, "replaced", -4, -2); err != nil || got.Score != -4 || got.Secondary != -2 || !got.Applied {
		t.Fatalf("replacement kept previous scores: %+v, %v", got, err)
	}
	best := boardFor(scoring.Descending, scoring.Best)
	if _, err := score(store, best, "first", 50, 9); err != nil {
		t.Fatal(err)
	}
	if got, err := score(store, best, "worse", 49, 999); err != nil || got.Score != 50 || got.Secondary != 9 || got.Applied {
		t.Fatalf("best spliced the scores of different attempts: %+v, %v", got, err)
	}
	if got, err := score(store, best, "better", 50, 10); err != nil || got.Secondary != 10 || !got.Applied {
		t.Fatalf("best ignored the improved tie breaker: %+v, %v", got, err)
	}
	ascending := boardFor(scoring.Ascending, scoring.Best)
	if _, err := score(store, ascending, "first", 100, 20); err != nil {
		t.Fatal(err)
	}
	if got, err := score(store, ascending, "faster", 90, 40); err != nil || got.Score != 90 || got.Secondary != 40 || !got.Applied {
		t.Fatalf("ascending best kept the slower pair: %+v, %v", got, err)
	}
	decrement := boardFor(scoring.Descending, scoring.Decrement)
	if got, err := score(store, decrement, "penalty", 3, 2); err != nil || got.Score != -3 || got.Secondary != -2 {
		t.Fatalf("decrement could not produce a signed penalty: %+v, %v", got, err)
	}
	if _, err := score(store, decrement, "invalid", -4, 1); !errors.Is(err, scoreboards.ErrInvalid) {
		t.Fatalf("decrement accepted a negative magnitude: %v", err)
	}

	increment := boardFor(scoring.Descending, scoring.Increment)
	type reply struct {
		score scoreboards.Submission
		err   error
	}
	start, replies := make(chan struct{}), make(chan reply, 8)
	for i := range 8 {
		target := store
		if i%2 != 0 {
			target = peer
		}
		go func() {
			<-start
			got, err := score(target, increment, "retry.same", 5, 2)
			replies <- reply{got, err}
		}()
	}
	close(start)
	for range 8 {
		if got := <-replies; got.err != nil || got.score.Score != 5 || got.score.Secondary != 2 || !got.score.Applied {
			t.Fatalf("concurrent retries applied more than once: %+v", got)
		}
	}
	if _, err := score(peer, increment, "retry.same", 6, 2); !errors.Is(err, scoreboards.ErrConflict) {
		t.Fatalf("same key accepted changed score: %v", err)
	}
	for i := range 8 {
		go func() {
			got, err := score(peer, increment, fmt.Sprintf("new.%d", i), 1, 0)
			replies <- reply{got, err}
		}()
	}
	for range 8 {
		if got := <-replies; got.err != nil {
			t.Fatal(got.err)
		}
	}
	atBound, err := score(store, increment, "bound", scoring.MaxScore-13, 0)
	if err != nil || atBound.Score != scoring.MaxScore {
		t.Fatalf("concurrent increments lost updates or were not applied: %+v, %v", atBound, err)
	}
	if _, err := score(peer, increment, "too-far", 1, 0); !errors.Is(err, scoreboards.ErrConflict) {
		t.Fatalf("counter silently overflowed: %v", err)
	}
}
