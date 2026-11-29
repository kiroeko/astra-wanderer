package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
)

func TestPostgresTournamentScoringAcrossHosts(t *testing.T) {
	entry, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	clock := testPostgresRankClock(t, ctx, entry, peer)
	clock(now)
	_, _, left, right := roomTestHostsWithWorker(t, ctx, entry)
	admin := roomTestSession(t, ctx, entry, Admin, "operator")
	p1, c1 := roomTestPlayer(t, ctx, entry)
	p2, c2 := roomTestPlayer(t, ctx, entry)
	p3, c3 := roomTestPlayer(t, ctx, entry)
	p4, c4 := roomTestPlayer(t, ctx, entry)

	create := func(name string) tournaments.Instance {
		t.Helper()
		var instance tournaments.Instance
		data, err := json.Marshal(tournaments.Schedule{Mode: "listing", Name: name, StartsAt: now.Add(-time.Minute), EndsAt: now.Add(2 * time.Minute),
			RewardGold: 70, MaxAttempts: 3, ScoringPolicy: tournaments.ScoringPolicy{Scoring: tournaments.Scores, Order: scoring.Ascending, Rule: scoring.Best}})
		if err != nil {
			t.Fatal(err)
		}
		roomTestRequest(t, ctx, left, http.MethodPost, "/v1/admin/tournaments", admin.AccessToken, string(data), http.StatusOK, &instance)
		if instance.Scoring != tournaments.Scores || instance.Order != scoring.Ascending || instance.Rule != scoring.Best {
			t.Fatalf("wrong score policy: %+v", instance)
		}
		return instance
	}
	instance := create("Scored race")
	route := "/v1/tournaments/" + instance.ID
	adminRanks := "/v1/admin/tournaments/" + instance.ID + "/rankings"
	for _, actor := range []struct {
		player    Session
		character Character
	}{{p1, c1}, {p2, c2}, {p3, c3}, {p4, c4}} {
		roomTestRequest(t, ctx, right, http.MethodPost, route+"/entries", actor.player.AccessToken,
			fmt.Sprintf("{%q:%q}", "character_id", actor.character.ID), http.StatusNoContent, nil)
	}
	if _, err := entry.Tournaments.SubmitScore(ctx, instance.ID, "unregistered", "key", scoring.Value{}); !errors.Is(err, tournaments.ErrNotFound) {
		t.Fatalf("unregistered character submitted a score: %v", err)
	}
	if _, err := entry.Tournaments.RecordAttempt(ctx, instance.ID, c1.ID, "win", true); !errors.Is(err, tournaments.ErrInvalid) {
		t.Fatalf("win input reached an explicit score instance: %v", err)
	}
	submit := func(store *Store, character, key string, value scoring.Value) tournaments.ScoreSubmission {
		t.Helper()
		result, err := store.Tournaments.SubmitScore(ctx, instance.ID, character, key, value)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	best := scoring.Value{Score: -3, Secondary: 9}
	first := submit(entry, c1.ID, "first", best)
	if !first.Applied || first.Value != best || first.AttemptsUsed != 1 {
		t.Fatalf("first score: %+v", first)
	}
	if result := submit(peer, c1.ID, "worse", scoring.Value{Score: 50}); result.Applied || result.Value != best || result.AttemptsUsed != 2 {
		t.Fatalf("worse result did not preserve the pair while spending an attempt: %+v", result)
	}
	if result := submit(peer, c1.ID, "first", best); result != first {
		t.Fatalf("duplicate score changed its receipt: %+v", result)
	}
	if _, err := entry.Tournaments.RecordAttempt(ctx, instance.ID, c1.ID, "first", false); !errors.Is(err, tournaments.ErrConflict) {
		t.Fatalf("request key crossed operations: %v", err)
	}
	if _, err := peer.Tournaments.SubmitScore(ctx, instance.ID, c1.ID, "first", scoring.Value{}); !errors.Is(err, tournaments.ErrConflict) {
		t.Fatalf("request key accepted different input: %v", err)
	}

	type attempt struct {
		receipt tournaments.ScoreSubmission
		err     error
	}
	results := make(chan attempt, 2)
	for _, store := range []*Store{entry, peer} {
		go func() {
			value, err := store.Tournaments.SubmitScore(ctx, instance.ID, c2.ID, "same", scoring.Value{})
			results <- attempt{value, err}
		}()
	}
	for range 2 {
		result := <-results
		if result.err != nil || !result.receipt.Applied || result.receipt.Score != 0 || result.receipt.AttemptsUsed != 1 {
			t.Fatalf("concurrent exact-zero receipt: %+v", result)
		}
	}
	submit(entry, c3.ID, "first", scoring.Value{Score: 0, Secondary: -1})
	if removed, err := peer.Tournaments.DeleteScore(ctx, instance.ID, c3.ID, "remove"); !removed || err != nil {
		t.Fatalf("delete did not remove an active score: %v %v", removed, err)
	}
	if result := submit(entry, c3.ID, "new", scoring.Value{Score: 0, Secondary: -1}); result.AttemptsUsed != 2 {
		t.Fatalf("delete refunded attempts: %+v", result)
	}
	if removed, err := peer.Tournaments.DeleteScore(ctx, instance.ID, c3.ID, "remove"); !removed || err != nil {
		t.Fatalf("delete replay lost its receipt: %v %v", removed, err)
	}
	if err := entry.ApplyRoomReward(ctx, RoomReward{ID: rand.Text(), Source: "contest", CountWin: true, Room: rand.Text(), Epoch: 1, Tick: 1,
		Mode: instance.Mode, OccurredAt: now, Gold: 5, Characters: []string{c4.ID}}); err != nil {
		t.Fatal(err)
	}
	var noScore tournaments.Entry
	roomTestRequest(t, ctx, left, http.MethodGet, route+"/entries?character_id="+c4.ID, p4.AccessToken, "", http.StatusOK, &noScore)
	if noScore.Value != nil || noScore.AttemptsUsed != 0 || noScore.Wins != 0 {
		t.Fatalf("room victory leaked into explicit score standings: %+v", noScore)
	}
	var page tournaments.RankPage
	roomTestRequest(t, ctx, left, http.MethodGet, route+"/leaderboard?limit=2", p1.AccessToken, "", http.StatusOK, &page)
	if len(page.Ranks) != 2 || page.Ranks[0].Character != c1.ID || page.Ranks[1].Character != c3.ID || page.NextCursor == "" {
		t.Fatalf("signed rankings or secondary tie order: %+v", page)
	}
	cursor := page.NextCursor
	page = tournaments.RankPage{}
	roomTestRequest(t, ctx, right, http.MethodGet, route+"/leaderboard?cursor="+cursor, p1.AccessToken, "", http.StatusOK, &page)
	if len(page.Ranks) != 1 || page.Ranks[0].Character != c2.ID || page.Ranks[0].Rank != 3 || page.Ranks[0].Value == nil || page.Ranks[0].Score != 0 {
		t.Fatalf("wrong cross-host continuation: %+v", page)
	}
	page = tournaments.RankPage{}
	roomTestRequest(t, ctx, right, http.MethodGet, route+"/leaderboard/around/"+c3.ID+"?limit=1", p1.AccessToken, "", http.StatusOK, &page)
	if len(page.Ranks) != 1 || page.Ranks[0].Character != c3.ID || page.Ranks[0].Rank != 2 || page.PrevCursor == "" || page.NextCursor == "" {
		t.Fatalf("wrong pair-aware nearby standings: %+v", page)
	}
	entries, err := peer.Tournaments.LookupRanks(ctx, instance.ID, []string{c4.ID, c2.ID, c1.ID})
	if err != nil || len(entries) != 2 || entries[0].Character != c1.ID || entries[1].Character != c2.ID || entries[1].Rank != 3 {
		t.Fatalf("wrong generic rank lookup: %+v %v", entries, err)
	}

	clock(instance.EndsAt.Add(5 * time.Second))
	for _, store := range []*Store{entry, peer} {
		if err := store.tournamentSettlement.Settle(ctx, instance.ID); err != nil {
			t.Fatal(err)
		}
	}
	var operator tournaments.OperatorRankPage
	roomTestRequest(t, ctx, right, http.MethodGet, adminRanks+"?character_id="+c2.ID, admin.AccessToken, "", http.StatusOK, &operator)
	if !operator.HistoricalEditable || operator.Tournament.Winner != c1.ID || len(operator.Entries) != 1 {
		t.Fatalf("negative score was not the settled winner: %+v", operator)
	}
	status, err := peer.Tournaments.OperatorRanks(ctx, instance.ID, c2.ID, "", 1)
	if err != nil || len(status.Entries) != 1 {
		t.Fatalf("could not read score revision: %+v %v", status, err)
	}
	revision := status.Entries[0].Revision
	body := fmt.Sprintf("{%q:%q,%q:%q,%q:true,%q:-70,%q:0}", "revision", revision, "reason", "Verified timing", "historical", "score", "secondary_score")
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, left.URL+adminRanks+"/"+c2.ID, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+admin.AccessToken)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", rand.Text())
	response, err := left.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		var problem map[string]any
		_ = json.NewDecoder(response.Body).Decode(&problem)
		t.Fatalf("generic rank correction returned %d: %+v", response.StatusCode, problem)
	}
	page, err = peer.Tournaments.Ranks(ctx, instance.ID, "", 1)
	if err != nil || len(page.Ranks) != 1 || page.Ranks[0].Character != c2.ID || page.Ranks[0].Score != -70 {
		t.Fatalf("historical correction not published: %+v %v", page, err)
	}
	original, err := InTx(ctx, entry, func(tx *sql.Tx) ([]tournaments.Rank, error) {
		event := TournamentLifecycleEvent{TournamentID: instance.ID, Schedule: instance.Schedule, Phase: tournaments.Ended}
		return event.TopEntries(ctx, tx, 3)
	})
	if err != nil || len(original) != 3 || original[0].Character != c1.ID || original[2].Character != c2.ID || original[2].Score != 0 {
		t.Fatalf("publication mutated the final source: %+v %v", original, err)
	}
	if err := peer.settlePendingRewards(ctx); err != nil {
		t.Fatal(err)
	}
	winner, err := peer.Inventory(ctx, p1.ID, c1.ID)
	if err != nil || winner.Currencies[GoldCurrency] != 70 {
		t.Fatalf("winner reward changed or duplicated: %+v %v", winner, err)
	}
	export, err := peer.ExportAccount(ctx, p2.ID, nil)
	if err != nil || len(export.TournamentEntries) != 1 {
		t.Fatalf("generic outcome missing from the private archive: %+v %v", export.TournamentEntries, err)
	}
	var exported struct {
		Score      *int64 `json:"score"`
		Historical *int64 `json:"historical_score"`
	}
	if err := json.Unmarshal(export.TournamentEntries[0], &exported); err != nil || exported.Score == nil || exported.Historical == nil ||
		*exported.Score != 0 || *exported.Historical != -70 {
		t.Fatalf("archive lost original or public correction: %+v %v", exported, err)
	}

	clock(now)
	canceled := create("Canceled race")
	if err := peer.tournamentPlayers.Enter(ctx, canceled.ID, p1.ID, c1.ID); err != nil {
		t.Fatal(err)
	}
	before, err := entry.Tournaments.SubmitScore(ctx, canceled.ID, c1.ID, "first", best)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := peer.tournamentAdmin.CancelTrusted(ctx, canceled.ID, "Race was called off"); err != nil {
		t.Fatal(err)
	}
	after, err := peer.Tournaments.SubmitScore(ctx, canceled.ID, c1.ID, "first", best)
	if err != nil || after != before {
		t.Fatalf("cancel blocked a successful score replay: %+v %v", after, err)
	}
	if _, err := peer.Tournaments.SubmitScore(ctx, canceled.ID, c1.ID, "new", best); !errors.Is(err, tournaments.ErrCanceled) {
		t.Fatalf("canceled instance accepted new score: %v", err)
	}
	if _, err := peer.Tournaments.DeleteScore(ctx, canceled.ID, c1.ID, "delete"); !errors.Is(err, tournaments.ErrCanceled) {
		t.Fatalf("canceled instance accepted score removal: %v", err)
	}
}
func TestPostgresTournamentScoringSeriesAndOverflow(t *testing.T) {
	a, b := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	now := time.Now().UTC().Truncate(time.Minute).Add(4 * time.Second)
	clock := testPostgresRankClock(t, ctx, a, b)
	clock(now)
	operator := roomTestSession(t, ctx, a, Admin, "operator")
	player, character := roomTestPlayer(t, ctx, a)
	input := tournaments.SeriesDefinition{Key: rand.Text(), Name: "Points series", Mode: rand.Text(), StartsAt: now.Add(-time.Second),
		DurationSeconds: 35, ResetSeconds: 60, RewardGold: 1, MaxAttempts: 2,
		ScoringPolicy: tournaments.ScoringPolicy{Scoring: tournaments.Scores, Order: scoring.Descending, Rule: scoring.Increment}}
	series, err := a.tournamentAdmin.CreateSeries(ctx, operator.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	if repeat, err := b.tournamentAdmin.CreateSeries(ctx, operator.ID, input); err != nil || repeat.ID != series.ID {
		t.Fatalf("same series definition did not replay: %+v %v", repeat, err)
	}
	changed := input
	changed.Rule = scoring.Decrement
	if _, err := b.tournamentAdmin.CreateSeries(ctx, operator.ID, changed); !errors.Is(err, tournaments.ErrConflict) {
		t.Fatalf("series was redefined with another score rule: %v", err)
	}
	page, err := b.Tournaments.SeriesInstances(ctx, series.Key, nil, 10)
	if err != nil || len(page.Instances) != 2 {
		t.Fatalf("series instances: %+v %v", page, err)
	}
	first, second := page.Instances[1], page.Instances[0]
	if first.ScoringPolicy != input.ScoringPolicy || second.ScoringPolicy != input.ScoringPolicy {
		t.Fatalf("instances did not inherit score policy: %+v %+v", first, second)
	}
	if err := b.tournamentPlayers.Enter(ctx, first.ID, player.ID, character.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tournaments.SubmitScore(ctx, first.ID, character.ID, "boundary", scoring.Value{Score: scoring.MaxScore}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Tournaments.SubmitScore(ctx, first.ID, character.ID, "overflow", scoring.Value{Score: 1}); !errors.Is(err, tournaments.ErrConflict) {
		t.Fatalf("out-of-range final score was accepted: %v", err)
	}
	withinBounds, err := a.Tournaments.SubmitScore(ctx, first.ID, character.ID, "overflow", scoring.Value{Secondary: 1})
	if err != nil || withinBounds.AttemptsUsed != 2 || withinBounds.Score != scoring.MaxScore || withinBounds.Secondary != 1 {
		t.Fatalf("failed overflow spent an attempt or claimed its key: %+v %v", withinBounds, err)
	}
	if _, err := b.Tournaments.SubmitScore(ctx, first.ID, character.ID, "over-quota", scoring.Value{}); !errors.Is(err, tournaments.ErrAttemptsExhausted) {
		t.Fatalf("over-quota score accepted: %v", err)
	}
	clock(second.StartsAt)
	if err := b.tournamentPlayers.Enter(ctx, second.ID, player.ID, character.ID); err != nil {
		t.Fatal(err)
	}
	var result tournaments.ScoreSubmission
	result, err = b.Tournaments.SubmitScore(ctx, second.ID, character.ID, "boundary", scoring.Value{})
	if err != nil || result.Score != 0 || result.AttemptsUsed != 1 {
		t.Fatalf("next instance reused prior scoring state: %+v %v", result, err)
	}
}
