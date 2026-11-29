package backend

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
)

func TestPostgresTournamentNearbyRanksAcrossHosts(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	base := time.Now().UTC().Truncate(time.Minute)
	at := testPostgresRankClock(t, ctx, store, peer)
	at(base)
	viewer := roomTestSession(t, ctx, store, Player, "game")
	operator := roomTestSession(t, ctx, peer, Operator, "operator")
	hosts := [2]*httptest.Server{
		httptest.NewServer(newScoreboardHTTPTestAPI(t, store, "tournament-nearby-a", nil)),
		httptest.NewServer(newScoreboardHTTPTestAPI(t, peer, "tournament-nearby-b", nil)),
	}
	for _, host := range hosts {
		t.Cleanup(host.Close)
	}

	definition := tournaments.SeriesDefinition{
		Key: "nearby-" + rand.Text(), Mode: "nearby-mode-" + rand.Text(), Name: "Nearby standings",
		StartsAt: base.Add(5 * time.Second), DurationSeconds: 12, ResetSeconds: 30, ResetOffsetSeconds: 5,
		RewardGold: 50,
	}
	series, err := store.tournamentAdmin.CreateSeries(ctx, operator.ID, definition)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { clearTournamentSeriesTestData(t, store, series.ID) })
	previous := tournamentSeriesTestInstance(t, ctx, peer, series, definition.StartsAt)
	at(previous.StartsAt)
	if err := store.Tournaments.MaterializeDueSeries(ctx); err != nil {
		t.Fatal(err)
	}
	next := tournamentSeriesTestInstance(t, ctx, peer, series, previous.StartsAt.Add(30*time.Second))
	if previous.ID == next.ID {
		t.Fatal("periods have the same ID")
	}
	players := make([]Character, 8)
	for index := range players {
		players[index], _, _ = tournamentSeriesTestCharacter(t, ctx, store, "Near "+strconv.Itoa(index))
	}
	slices.SortFunc(players, func(a, b Character) int { return cmp.Compare(a.ID, b.ID) })
	ids := make([]string, len(players))
	scores := []uint64{math.MaxUint64 - 2, math.MaxUint64 - 3, math.MaxUint64 - 3, math.MaxUint64 - 3, 33, 11, 0, math.MaxUint64 - 1}
	for index, player := range players {
		if err := store.tournamentPlayers.Enter(ctx, previous.ID, player.AccountID, player.ID); err != nil {
			t.Fatal(err)
		}
		ids[index] = player.ID
		// Seed large exact scores to exercise numeric rank boundaries without
		// simulating billions of legitimate matches.
		if _, err := store.db.ExecContext(ctx, `UPDATE tournament_entries SET wins = $3::text::numeric,
			attempts_used = $3::text::numeric, extra_attempts = $4, disqualified = $5
			WHERE tournament_id = $1 AND character_id = $2`,
			previous.ID, player.ID, strconv.FormatUint(scores[index], 10), index, index == 7); err != nil {
			t.Fatal(err)
		}
	}
	path := func(instance, character, limit string) string {
		result := "/v1/tournaments/" + instance + "/leaderboard/around/" + character
		if limit != "" {
			result += "?limit=" + limit
		}
		return result
	}
	withCursor := func(path, cursor string) string {
		delimiter := "?"
		if strings.Contains(path, "?") {
			delimiter = "&"
		}
		return path + delimiter + "cursor=" + url.QueryEscape(cursor)
	}
	readPage := func(host *httptest.Server, instance, character, limit, cursor string) tournaments.RankPage {
		t.Helper()
		target := path(instance, character, limit)
		if cursor != "" {
			target = withCursor(target, cursor)
		}
		var result tournaments.RankPage
		roomTestRequest(t, ctx, host, http.MethodGet, target, viewer.AccessToken, "", http.StatusOK, &result)
		if result.Ranks == nil {
			t.Fatal("successful nearby lookup returned null")
		}
		if len(result.Ranks) == 0 && (result.PrevCursor != "" || result.NextCursor != "") {
			t.Fatal("an empty result returned a continuation cursor")
		}
		return result
	}
	read := func(host *httptest.Server, instance, character, limit string) []tournaments.Rank {
		t.Helper()
		return readPage(host, instance, character, limit, "").Ranks
	}
	assertWindow := func(got, want []tournaments.Rank) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Fatalf("nearby window differs from the published board:\ngot  %+v\nwant %+v", got, want)
		}
	}
	board := func(host *httptest.Server, instance string) []tournaments.Rank {
		t.Helper()
		var page tournaments.RankPage
		roomTestRequest(t, ctx, host, http.MethodGet, "/v1/tournaments/"+instance+"/leaderboard",
			viewer.AccessToken, "", http.StatusOK, &page)
		return page.Ranks
	}
	active := board(hosts[0], previous.ID)
	if len(active) != 7 {
		t.Fatalf("public board includes missing or disqualified entries: %+v", active)
	}
	for index, entry := range active {
		if entry.Character != ids[index] || entry.Name != players[index].Name || entry.Rank != uint64(index+1) ||
			entry.Wins != scores[index] || entry.AttemptsUsed != scores[index] ||
			entry.ExtraAttempts != uint32(index) || entry.MaxAttempts != 0 {
			t.Fatalf("loss of exact rank, score, or attempt fields: %+v", entry)
		}
	}
	topPath := "/v1/tournaments/" + previous.ID + "/leaderboard?limit=2"
	var top, secondPage tournaments.RankPage
	roomTestRequest(t, ctx, hosts[0], http.MethodGet, topPath, viewer.AccessToken, "", http.StatusOK, &top)
	assertWindow(top.Ranks, active[:2])
	if top.NextCursor == "" || top.PrevCursor != "" {
		t.Fatalf("unexpected top cursor: %+v", top)
	}
	roomTestRequest(t, ctx, hosts[1], http.MethodGet, withCursor(topPath, top.NextCursor), viewer.AccessToken, "", http.StatusOK, &secondPage)
	assertWindow(secondPage.Ranks, active[2:4])
	roomTestRequest(t, ctx, hosts[1], http.MethodGet, withCursor("/v1/tournaments/"+next.ID+"/leaderboard", top.NextCursor),
		viewer.AccessToken, "", http.StatusBadRequest, nil)
	lookup, err := json.Marshal(rankLookupInput{Characters: []string{ids[6], ids[2], ids[2], ids[7], rand.Text()}})
	if err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, hosts[1], http.MethodPost, "/v1/tournaments/"+previous.ID+"/leaderboard/lookup",
		viewer.AccessToken, string(lookup), http.StatusOK, &secondPage)
	assertWindow(secondPage.Ranks, []tournaments.Rank{active[2], active[6]})
	roomTestRequest(t, ctx, hosts[0], http.MethodPost, "/v1/tournaments/"+next.ID+"/leaderboard/lookup",
		viewer.AccessToken, string(lookup), http.StatusOK, &secondPage)
	assertWindow(secondPage.Ranks, nil)

	filter := url.Values{"mode": {definition.Mode}, "limit": {"1"},
		"starts_before": {next.EndsAt.Format(time.RFC3339Nano)}, "ends_after": {previous.StartsAt.Format(time.RFC3339Nano)}}
	var directory tournaments.Directory
	roomTestRequest(t, ctx, hosts[0], http.MethodGet, "/v1/tournaments?"+filter.Encode(), viewer.AccessToken, "", http.StatusOK, &directory)
	if len(directory.Tournaments) != 1 || directory.Tournaments[0].ID != next.ID || directory.NextCursor == "" {
		t.Fatalf("unexpected filtered directory: %+v", directory)
	}
	filter.Set("after", directory.NextCursor)
	directory = tournaments.Directory{}
	roomTestRequest(t, ctx, hosts[1], http.MethodGet, "/v1/tournaments?"+filter.Encode(), viewer.AccessToken, "", http.StatusOK, &directory)
	if len(directory.Tournaments) != 1 || directory.Tournaments[0].ID != previous.ID || directory.NextCursor != "" {
		t.Fatalf("directory continuation did not return older schedule: %+v", directory)
	}
	filter.Set("mode", "other")
	roomTestRequest(t, ctx, hosts[0], http.MethodGet, "/v1/tournaments?"+filter.Encode(), viewer.AccessToken, "", http.StatusBadRequest, nil)
	roomTestRequest(t, ctx, hosts[1], http.MethodGet, "/v1/tournaments?mode=x&mode=y", viewer.AccessToken, "", http.StatusBadRequest, nil)
	for _, host := range hosts {
		assertWindow(read(host, previous.ID, ids[2], "1"), active[2:3])
		assertWindow(read(host, previous.ID, ids[2], "4"), active[1:5])
		assertWindow(read(host, previous.ID, ids[0], "4"), active[:4])
		assertWindow(read(host, previous.ID, ids[6], "4"), active[3:])
		assertWindow(read(host, previous.ID, ids[2], ""), active)
		assertWindow(read(host, previous.ID, ids[4], "100"), active)
		assertWindow(read(host, previous.ID, ids[7], "3"), nil)
		assertWindow(read(host, previous.ID, rand.Text(), "3"), nil)
		assertWindow(read(host, next.ID, ids[2], "3"), nil)
	}
	anchor := ids[3]
	middle := readPage(hosts[0], previous.ID, anchor, "3", "")
	assertWindow(middle.Ranks, active[2:5])
	if middle.PrevCursor == "" || middle.NextCursor == "" || middle.PrevCursor == middle.NextCursor {
		t.Fatalf("middle page did not issue distinct directional cursors: %+v", middle)
	}
	upper := readPage(hosts[1], previous.ID, anchor, "3", middle.PrevCursor)
	lower := readPage(hosts[1], previous.ID, anchor, "3", middle.NextCursor)
	assertWindow(upper.Ranks, active[:2])
	assertWindow(lower.Ranks, active[5:])
	if upper.PrevCursor != "" || upper.NextCursor == "" || lower.PrevCursor == "" || lower.NextCursor != "" {
		t.Fatalf("rank window has invalid edge cursors: top=%+v bottom=%+v", upper, lower)
	}
	assertWindow(readPage(hosts[0], previous.ID, anchor, "3", upper.NextCursor).Ranks, middle.Ranks)
	assertWindow(readPage(hosts[0], previous.ID, anchor, "3", lower.PrevCursor).Ranks, middle.Ranks)
	staleHidden := readPage(hosts[0], previous.ID, ids[2], "3", "").PrevCursor
	staleChanged := readPage(hosts[0], previous.ID, ids[0], "1", "").NextCursor
	if staleHidden == "" || staleChanged == "" {
		t.Fatal("missing cursors needed to verify a later historical correction")
	}

	valid := path(previous.ID, ids[0], "1")
	roomTestRequest(t, ctx, hosts[0], http.MethodGet, valid, "", "", http.StatusUnauthorized, nil)
	roomTestRequest(t, ctx, hosts[1], http.MethodGet, valid, operator.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, hosts[0], http.MethodGet, path(rand.Text(), ids[0], "1"),
		viewer.AccessToken, "", http.StatusNotFound, nil)
	for _, invalid := range []string{
		path(previous.ID, ids[0], "0"), path(previous.ID, ids[0], "101"), path(previous.ID, ids[0], "bad"),
		path(previous.ID, "%21", "1"), path("%21", ids[0], "1"),
		withCursor(path(previous.ID, ids[0], "3"), middle.PrevCursor),
		withCursor(path(next.ID, anchor, "3"), middle.NextCursor),
		withCursor(path(previous.ID, anchor, "3"), "%"),
	} {
		roomTestRequest(t, ctx, hosts[1], http.MethodGet, invalid, viewer.AccessToken, "", http.StatusBadRequest, nil)
	}

	at(next.StartsAt)
	if err := store.tournamentSettlement.Settle(ctx, previous.ID); err != nil {
		t.Fatal(err)
	}
	for _, correction := range []struct {
		character string
		hide      bool
	}{{ids[0], false}, {ids[1], true}} {
		if _, err := InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
			var edit *tournaments.RankCorrection
			if !correction.hide {
				wins := "0"
				edit = &tournaments.RankCorrection{Wins: &wins}
			}
			return struct{}{}, tournaments.UpdateRankTx(ctx, tx, previous.ID, correction.character, 1, edit, true)
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := peer.tournamentPlayers.Enter(ctx, next.ID, players[1].AccountID, ids[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.Tournaments.RecordAttempt(ctx, next.ID, ids[1], "next-period-win", true); err != nil {
		t.Fatal(err)
	}
	history := board(hosts[1], previous.ID)
	historyIDs := []string{ids[2], ids[3], ids[4], ids[5], ids[0], ids[6]}
	if len(history) != len(historyIDs) {
		t.Fatalf("historical board contains a hidden entry: %+v", history)
	}
	for index, entry := range history {
		if entry.Character != historyIDs[index] || entry.Rank != uint64(index+1) {
			t.Fatalf("unexpected published historical order: %+v", history)
		}
	}
	if history[4].Wins != 0 || history[4].AttemptsUsed != scores[0] {
		t.Fatalf("historical publication did not retain the actual attempts: %+v", history[4])
	}
	roomTestRequest(t, ctx, hosts[1], http.MethodGet, withCursor(topPath, top.NextCursor), viewer.AccessToken, "", http.StatusBadRequest, nil)
	assertWindow(read(hosts[0], previous.ID, ids[3], "4"), history[:4])
	assertWindow(read(hosts[1], previous.ID, ids[0], "1"), history[4:5])
	assertWindow(read(hosts[0], previous.ID, ids[1], "4"), nil)
	assertWindow(read(hosts[1], previous.ID, ids[7], "4"), nil)
	roomTestRequest(t, ctx, hosts[0], http.MethodGet, withCursor(path(previous.ID, ids[2], "3"), staleHidden),
		viewer.AccessToken, "", http.StatusBadRequest, nil)
	roomTestRequest(t, ctx, hosts[1], http.MethodGet, withCursor(path(previous.ID, ids[0], "1"), staleChanged),
		viewer.AccessToken, "", http.StatusBadRequest, nil)
	current := read(hosts[0], next.ID, ids[1], "4")
	if len(current) != 1 || current[0].Character != ids[1] || current[0].Rank != 1 || current[0].Wins != 1 {
		t.Fatalf("a result from another period leaked into current standings: %+v", current)
	}
}
