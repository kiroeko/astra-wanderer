package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresOperatorTournamentRankModeration(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	at := testPostgresRankClock(t, ctx, store, peer)
	at(now)
	newSession := func(role Role) Session {
		t.Helper()
		username, password := rand.Text(), rand.Text()
		if _, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: username, DisplayName: "Tournament operator", Password: password}, role); err != nil {
			t.Fatal(err)
		}
		session, err := store.login(ctx, username, password, "operator")
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	admin, operator := newSession(Admin), newSession(Operator)
	first, _, _ := tournamentSeriesTestCharacter(t, ctx, store, "First entrant")
	second, _, _ := tournamentSeriesTestCharacter(t, ctx, store, "Second entrant")
	waiting, _, _ := tournamentSeriesTestCharacter(t, ctx, peer, "Waiting entrant")
	instance, err := store.tournamentAdmin.Create(ctx, admin.ID, tournaments.Schedule{
		Mode: "moderated-" + rand.Text(), Name: "Tournament rank moderation", StartsAt: now.Add(10 * time.Second),
		EndsAt: now.Add(time.Minute), RewardGold: 50, MaxEntrants: 2, MaxAttempts: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, character := range []Character{first, second} {
		if err := store.tournamentPlayers.Enter(ctx, instance.ID, character.AccountID, character.ID); err != nil {
			t.Fatal(err)
		}
	}
	host := operatorTestHost(t, peer, nil)
	path := "/v1/admin/tournaments/" + instance.ID + "/rankings"
	readEntry := func(character string) tournaments.OperatorRank {
		t.Helper()
		var page tournaments.OperatorRankPage
		roomTestRequest(t, ctx, host, "GET", path+"?character_id="+character, operator.AccessToken, "", 200, &page)
		if page.Tournament.EntrantCount != 2 || !page.Editable || page.HistoricalEditable || len(page.Entries) != 1 || page.Entries[0].Character != character {
			t.Fatalf("incorrect tournament rank lookup: %+v", page)
		}
		return page.Entries[0]
	}
	change := func(session Session, method, character, key, body string, status int) {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, method, host.URL+path+"/"+character, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+session.AccessToken)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Idempotency-Key", key)
		response, err := host.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != status {
			var detail map[string]any
			json.NewDecoder(response.Body).Decode(&detail)
			t.Fatalf("%s %s returned %d, want %d: %v", method, character, response.StatusCode, status, detail)
		}
	}
	correction := func(revision, wins, reason string) string {
		return fmt.Sprintf(`{"revision":%q,"wins":%q,"reason":%q}`, revision, wins, reason)
	}
	scheduled, err := peer.Tournaments.OperatorRanks(ctx, instance.ID, first.ID, "", 50)
	if err != nil || scheduled.Editable || len(scheduled.Entries) != 1 {
		t.Fatalf("moderation opened before the start: %+v %v", scheduled, err)
	}
	change(admin, "PUT", first.ID, "scheduled-attempt", correction(scheduled.Entries[0].Revision, "0", "Scheduled round"), 409)
	at(instance.StartsAt)
	for _, character := range []Character{first, second} {
		if _, err := peer.Tournaments.RecordAttempt(ctx, instance.ID, character.ID, "initial-win", true); err != nil {
			t.Fatal(err)
		}
	}
	before := readEntry(first.ID)
	change(admin, "PUT", first.ID, "early-historical", fmt.Sprintf(`{"revision":%q,"wins":"0","reason":"Historical only","historical":true}`, before.Revision), 409)
	if _, err := store.Tournaments.RecordAttempt(ctx, instance.ID, first.ID, "a-loss", false); err != nil {
		t.Fatal(err)
	}
	change(admin, "PUT", first.ID, "stale", correction(before.Revision, "2", "Judge review"), 409)
	afterLoss := readEntry(first.ID)
	if _, err := store.Tournaments.GrantAttempts(ctx, instance.ID, first.ID, "extra", 2); err != nil {
		t.Fatal(err)
	}
	current := readEntry(first.ID)
	if current.AttemptsUsed != "2" || current.ExtraAttempts != 2 || current.Wins != "1" ||
		current.Revision == afterLoss.Revision || afterLoss.Revision == before.Revision {
		t.Fatalf("unexpected current tournament rank: %+v", current)
	}
	body := correction(current.Revision, "2", "Judge review")
	change(operator, "PUT", first.ID, "role-denied", body, 403)
	change(admin, "PUT", first.ID, "no-reason", correction(current.Revision, "2", ""), 400)
	change(admin, "PUT", first.ID, "too-many", correction(current.Revision, "3", "Too many wins"), 400)
	constraint := "rank_audit_fixture_" + strings.ToLower(rand.Text())
	if _, err := store.db.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE audit_log ADD CONSTRAINT %s
        CHECK (action <> 'correct_tournament_rank' OR target <> '%s')`, constraint, instance.ID)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		work, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if _, err := peer.db.ExecContext(work, "ALTER TABLE audit_log DROP CONSTRAINT IF EXISTS "+constraint); err != nil {
			t.Error(err)
		}
	})
	change(admin, "PUT", first.ID, "correction", body, 500)
	if after := readEntry(first.ID); after != current {
		t.Fatalf("the rank edit escaped a failed audit: %+v", after)
	}
	if _, err := peer.db.ExecContext(ctx, "ALTER TABLE audit_log DROP CONSTRAINT "+constraint); err != nil {
		t.Fatal(err)
	}
	change(admin, "PUT", first.ID, "correction", body, 204)
	change(admin, "PUT", first.ID, "correction", body, 204)
	change(admin, "PUT", first.ID, "correction", correction(current.Revision, "1", "Judge review"), 409)
	corrected := readEntry(first.ID)
	if corrected.Wins != "2" || corrected.Rank != 1 || corrected.Revision == current.Revision || corrected.AttemptsUsed != "2" {
		t.Fatalf("incorrect corrected tournament rank: %+v", corrected)
	}
	if runnerUp := readEntry(second.ID); runnerUp.Rank != 2 {
		t.Fatalf("filtered result lost global rank: %+v", runnerUp)
	}
	disqualifyBody := fmt.Sprintf(`{"revision":%q,"reason":"Rule violation"}`, corrected.Revision)
	change(operator, "DELETE", first.ID, "role-delete-denied", disqualifyBody, 403)
	change(admin, "DELETE", first.ID, "disqualification", disqualifyBody, 204)
	entry := readEntry(first.ID)
	if !entry.Disqualified || entry.Rank != 0 || entry.Wins != "2" || entry.AttemptsUsed != "2" ||
		entry.ExtraAttempts != 2 || entry.Revision == corrected.Revision {
		t.Fatalf("disqualification lost entry history: %+v", entry)
	}
	if err := store.tournamentPlayers.Enter(ctx, instance.ID, first.AccountID, first.ID); !errors.Is(err, tournaments.ErrEntryDisqualified) {
		t.Fatalf("disqualified entrant rejoined: %v", err)
	}
	if err := store.tournamentPlayers.Enter(ctx, instance.ID, waiting.AccountID, waiting.ID); !errors.Is(err, tournaments.ErrFull) {
		t.Fatalf("disqualification reopened capacity: %v", err)
	}
	if _, err := store.Tournaments.GrantAttempts(ctx, instance.ID, first.ID, "new-grant", 1); !errors.Is(err, tournaments.ErrEntryDisqualified) {
		t.Fatalf("new grant accepted for disqualified entrant: %v", err)
	}
	if _, err := store.Tournaments.RecordAttempt(ctx, instance.ID, first.ID, "new-win", true); !errors.Is(err, tournaments.ErrEntryDisqualified) {
		t.Fatalf("new win accepted for disqualified entrant: %v", err)
	}
	if retry, err := store.Tournaments.RecordAttempt(ctx, instance.ID, first.ID, "initial-win", true); err != nil || retry.AttemptsUsed != 1 {
		t.Fatalf("previous attempt receipt changed: %+v %v", retry, err)
	}
	reward := RoomReward{ID: rand.Text(), Source: "tournament-test", CountWin: true, Room: rand.Text(), Epoch: 1, Tick: 1,
		Mode: instance.Mode, Characters: []string{first.ID}, Gold: 5, OccurredAt: instance.StartsAt}
	if err := store.ApplyRoomReward(ctx, reward); err != nil {
		t.Fatalf("disqualification broke match rewards: %v", err)
	}
	if current := readEntry(first.ID); current != entry {
		t.Fatalf("match reward changed disqualified entry: %+v", current)
	}
	modeRanks, err := store.Leaderboard(ctx, instance.Mode, "", "", 10)
	if err != nil || len(modeRanks.Entries) != 1 || modeRanks.Entries[0].Character != first.ID || modeRanks.Entries[0].Wins != 1 {
		t.Fatalf("disqualification affected competition outside this round: %+v %v", modeRanks, err)
	}
	publicPage, err := store.Tournaments.Ranks(ctx, instance.ID, "", 100)
	board := publicPage.Ranks
	if err != nil || len(board) != 1 || board[0].Character != second.ID || board[0].Rank != 1 {
		t.Fatalf("incorrect public tournament board: %+v %v", board, err)
	}
	active := readEntry(second.ID)
	at(instance.EndsAt)
	closed, err := peer.Tournaments.OperatorRanks(ctx, instance.ID, "", "", 50)
	if err != nil || closed.Editable || closed.HistoricalEditable || closed.Tournament.SettledAt != nil {
		t.Fatalf("moderation did not close at the finish: %+v %v", closed, err)
	}
	change(admin, "DELETE", second.ID, "closed-attempt", fmt.Sprintf(`{"revision":%q,"reason":"Expired round"}`, active.Revision), 409)
	at(instance.EndsAt.Add(5 * time.Second))
	for _, host := range []*Store{store, peer} {
		if err := host.tournamentSettlement.Settle(ctx, instance.ID); err != nil {
			t.Fatal(err)
		}
	}
	change(admin, "DELETE", first.ID, "disqualification", disqualifyBody, 204)
	settled, err := peer.Tournaments.OperatorRanks(ctx, instance.ID, "", "", 50)
	if err != nil || settled.Editable || !settled.HistoricalEditable || settled.Tournament.Winner != second.ID || settled.Tournament.SettledAt == nil {
		t.Fatalf("settled tournament chose wrong winner: %+v %v", settled, err)
	}
	change(admin, "PUT", second.ID, "late-active", correction(active.Revision, "0", "Active only"), 409)
	historicalCorrection := fmt.Sprintf(`{"revision":%q,"wins":"0","reason":"Correct public history","historical":true}`, active.Revision)
	change(operator, "PUT", second.ID, "historical-denied", historicalCorrection, 403)
	change(admin, "PUT", second.ID, "historical-over-limit", strings.Replace(historicalCorrection, `"wins":"0"`, `"wins":"2"`, 1), 400)
	change(admin, "PUT", second.ID, "historical-correction", historicalCorrection, 204)
	change(admin, "PUT", second.ID, "historical-correction", historicalCorrection, 204)
	publicPage, err = store.Tournaments.Ranks(ctx, instance.ID, "", 100)
	board = publicPage.Ranks
	if err != nil || len(board) != 1 || board[0].Wins != 0 || board[0].Character != second.ID {
		t.Fatalf("published board did not use the historical correction: %+v %v", board, err)
	}
	publication, err := store.Tournaments.OperatorRanks(ctx, instance.ID, second.ID, "", 50)
	if err != nil || len(publication.Entries) != 1 || publication.Entries[0].Wins != "0" || publication.Entries[0].Revision == active.Revision ||
		publication.Entries[0].HistoricalHidden || publication.Entries[0].Rank != 1 || publication.Tournament.Winner != second.ID {
		t.Fatalf("incorrect historical correction: %+v %v", publication, err)
	}
	hide := func(revision string) string {
		return fmt.Sprintf(`{"revision":%q,"reason":"Remove from public history","historical":true}`, revision)
	}
	change(admin, "DELETE", second.ID, "historical-stale", hide(active.Revision), 409)
	change(admin, "DELETE", second.ID, "historical-hide", hide(publication.Entries[0].Revision), 204)
	change(admin, "DELETE", second.ID, "historical-hide", hide(publication.Entries[0].Revision), 204)
	publicPage, err = peer.Tournaments.Ranks(ctx, instance.ID, "", 100)
	board = publicPage.Ranks
	if err != nil || len(board) != 0 {
		t.Fatalf("historically hidden entry remained on public board: %+v %v", board, err)
	}
	publication, err = peer.Tournaments.OperatorRanks(ctx, instance.ID, second.ID, "", 50)
	if err != nil || len(publication.Entries) != 1 || !publication.Entries[0].HistoricalHidden || publication.Entries[0].Disqualified ||
		publication.Entries[0].Rank != 0 || publication.Entries[0].Wins != "0" || publication.Tournament.Winner != second.ID {
		t.Fatalf("historical hiding changed original tournament facts: %+v %v", publication, err)
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	final := TournamentLifecycleEvent{TournamentID: instance.ID, Phase: tournaments.Ended, Schedule: instance.Schedule}
	finalRanks, err := final.TopEntries(ctx, tx, 10)
	if err != nil || len(finalRanks) != 1 || finalRanks[0].Character != second.ID || finalRanks[0].Wins != 1 || finalRanks[0].AttemptsUsed != 1 {
		t.Fatalf("late lifecycle callback lost original standings: %+v %v", finalRanks, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := peer.settlePendingRewards(ctx); err != nil {
		t.Fatal(err)
	}
	firstBag, err := store.Inventory(ctx, first.AccountID, first.ID)
	if err != nil || firstBag.Currencies[GoldCurrency] != 5 {
		t.Fatalf("incorrect match-only payout for disqualified entrant: %+v %v", firstBag, err)
	}
	secondBag, err := peer.Inventory(ctx, second.AccountID, second.ID)
	if err != nil || secondBag.Currencies[GoldCurrency] != 50 {
		t.Fatalf("incorrect winner payout: %+v %v", secondBag, err)
	}
	var audited int
	err = peer.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE actor_id = $1 AND target = $2
		AND outcome = 'success' AND details->'change'->>'character_id' = $3
		AND action IN ('correct_tournament_rank', 'disqualify_tournament_entry')`, admin.ID, instance.ID, first.ID).Scan(&audited)
	if err != nil || audited != 2 {
		t.Fatalf("expected two audited rank changes, got %d: %v", audited, err)
	}
	err = peer.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE actor_id = $1 AND target = $2
		AND outcome = 'success' AND details->'change'->>'character_id' = $3
		AND action IN ('correct_historical_tournament_rank', 'hide_historical_tournament_entry')`, admin.ID, instance.ID, second.ID).Scan(&audited)
	if err != nil || audited != 2 {
		t.Fatalf("expected two audited historical changes, got %d: %v", audited, err)
	}
}

func TestPostgresOperatorTournamentRankPages(t *testing.T) {
	store := testPostgresStore(t)
	ctx := t.Context()
	now := time.Now().UTC()
	a, _, _ := tournamentSeriesTestCharacter(t, ctx, store, "Tournament tie A")
	b, _, _ := tournamentSeriesTestCharacter(t, ctx, store, "Tournament tie B")
	c, _, _ := tournamentSeriesTestCharacter(t, ctx, store, "Tournament disqualified")
	instance, err := store.tournamentAdmin.Create(ctx, a.AccountID, tournaments.Schedule{
		Mode: "paged-" + rand.Text(), Name: "Page tournament", StartsAt: now.Add(-time.Minute),
		EndsAt: now.Add(time.Minute), RewardGold: 50,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, character := range []Character{a, b, c} {
		if err := store.tournamentPlayers.Enter(ctx, instance.ID, character.AccountID, character.ID); err != nil {
			t.Fatal(err)
		}
	}
	const wins = "18446744073709551615"
	if _, err := store.db.ExecContext(ctx, `UPDATE tournament_entries SET wins = $2::text::numeric,
		attempts_used = $2::text::numeric, disqualified = character_id = $3 WHERE tournament_id = $1`, instance.ID, wins, c.ID); err != nil {
		t.Fatal(err)
	}
	order := []string{a.ID, b.ID}
	slices.Sort(order)
	order = append(order, c.ID)
	after := ""
	for i, character := range order {
		page, err := store.Tournaments.OperatorRanks(ctx, instance.ID, "", after, 1)
		if err != nil || len(page.Entries) != 1 || page.Entries[0].Character != character {
			t.Fatalf("page %d got %+v %v", i, page, err)
		}
		entry := page.Entries[0]
		if entry.Wins != wins || entry.AttemptsUsed != wins || entry.Disqualified != (i == 2) ||
			!entry.Disqualified && entry.Rank != uint64(i+1) || entry.Disqualified && entry.Rank != 0 {
			t.Fatalf("incorrect exact counters or rank: %+v", entry)
		}
		after = page.NextCursor
		if (after == "") != (i == len(order)-1) {
			t.Fatalf("page %d cursor=%q", i, after)
		}
		if i == 0 {
			if _, err := store.Tournaments.OperatorRanks(ctx, rand.Text(), "", after, 1); !errors.Is(err, tournaments.ErrInvalid) {
				t.Fatalf("cursor was accepted against the wrong tournament: %v", err)
			}
		}
	}
}
