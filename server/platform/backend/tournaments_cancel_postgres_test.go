package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	tournamentapp "github.com/kiroeko/astra-wanderer/server/platform/application/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
)

type tournamentCancellationFixture struct {
	writer, reader *Store
	first, second  *httptest.Server
	admin, viewer  Session
	entrant        Character
	at             func(time.Time)
	now            time.Time
}

func newTournamentCancellationFixture(t *testing.T) tournamentCancellationFixture {
	t.Helper()
	ctx := t.Context()
	writer, reader := testPostgresStore(t), testPostgresStore(t)
	now := time.Now().UTC().Truncate(time.Minute).Add(time.Minute)
	at := testPostgresRankClock(t, ctx, writer, reader)
	at(now)
	owner, entrant := roomTestPlayer(t, ctx, writer)
	first := httptest.NewServer(newScoreboardHTTPTestAPI(t, writer, "tournament-cancel-first", nil))
	t.Cleanup(first.Close)
	second := httptest.NewServer(newScoreboardHTTPTestAPI(t, reader, "tournament-cancel-second", nil))
	t.Cleanup(second.Close)
	return tournamentCancellationFixture{
		writer: writer, reader: reader, first: first, second: second,
		admin: roomTestSession(t, ctx, writer, Admin, "operator"), viewer: owner, entrant: entrant, at: at, now: now,
	}
}

func (f tournamentCancellationFixture) create(t *testing.T, name string, start, end time.Time) tournaments.Instance {
	t.Helper()
	instance, err := f.writer.tournamentAdmin.Create(t.Context(), f.admin.ID, tournaments.Schedule{
		Mode: "cancel-" + rand.Text(), Name: name, StartsAt: start, EndsAt: end, RewardGold: 70,
		RewardItem: ItemStack{Key: "cancel-medal", Quantity: 1}, MaxAttempts: 5,
	})
	if err != nil {
		t.Fatal(err)
	}
	return instance
}

func requestTournamentCancellation(t *testing.T, host *httptest.Server, actor Session, id, key, reason string, status int) tournaments.Cancellation {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, host.URL+"/v1/admin/tournaments/"+id+"/cancel",
		strings.NewReader(fmt.Sprintf("{\"reason\":%q}", reason)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+actor.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	response, err := host.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var body bytes.Buffer
	if _, err := body.ReadFrom(response.Body); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != status {
		t.Fatalf("cancel returned %d want %d: %s", response.StatusCode, status, body.String())
	}
	var receipt tournaments.Cancellation
	if status == http.StatusOK {
		if err := json.Unmarshal(body.Bytes(), &receipt); err != nil || receipt.ID != id || receipt.CanceledAt.IsZero() {
			t.Fatalf("invalid cancellation receipt: %s %v", body.String(), err)
		}
	}
	return receipt
}

func TestPostgresTournamentCancellationAcrossHosts(t *testing.T) {
	f := newTournamentCancellationFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	now := f.now
	future := f.create(t, "Scheduled", now.Add(time.Minute), now.Add(2*time.Minute))
	active := f.create(t, "Open contest", now.Add(-time.Minute), now.Add(10*time.Second))
	if err := f.writer.tournamentPlayers.Enter(ctx, active.ID, f.viewer.ID, f.entrant.ID); err != nil {
		t.Fatal(err)
	}
	prior, err := f.reader.Tournaments.RecordAttempt(ctx, active.ID, f.entrant.ID, "verified-win", true)
	if err != nil || prior.AttemptsUsed != 1 {
		t.Fatalf("seed score: %+v %v", prior, err)
	}
	ranked := RoomReward{ID: rand.Text(), Room: rand.Text(), Epoch: 1, Tick: 1, Mode: active.Mode,
		Source: "cancel-fixture", CountWin: true, Characters: []string{f.entrant.ID}, Gold: 5, OccurredAt: now}
	stagePostgresRankTestReward(t, ctx, f.writer, ranked)
	const reason = "Cancel announced event"
	requestTournamentCancellation(t, f.first, f.viewer, active.ID, "wrong-scope", reason, 403)
	moderator := roomTestSession(t, ctx, f.writer, Moderator, "operator")
	requestTournamentCancellation(t, f.first, moderator, active.ID, "wrong-role", reason, 403)
	requestTournamentCancellation(t, f.first, f.admin, active.ID, "", reason, 400)
	requestTournamentCancellation(t, f.first, f.admin, active.ID, "empty-reason", "  ", 400)

	futureReceipt, err := f.writer.tournamentAdmin.CancelTrusted(ctx, future.ID, "Cancel before opening")
	if err != nil || futureReceipt.ID != future.ID || !futureReceipt.CanceledAt.Before(future.StartsAt) {
		t.Fatalf("future cancellation: %+v %v", futureReceipt, err)
	}
	if replay, err := f.reader.tournamentAdmin.CancelTrusted(ctx, future.ID, "Repeat trusted cancellation"); err != nil ||
		replay.ID != futureReceipt.ID || !replay.CanceledAt.Equal(futureReceipt.CanceledAt) {
		t.Fatalf("trusted cancellation recomputed original receipt: %+v %v", replay, err)
	}
	receipt := requestTournamentCancellation(t, f.first, f.admin, active.ID, "cancel-active", reason, 200)
	if retry := requestTournamentCancellation(t, f.second, f.admin, active.ID, "cancel-active", reason, 200); retry != receipt {
		t.Fatalf("cross-host cancellation replay changed: %+v vs %+v", retry, receipt)
	}
	requestTournamentCancellation(t, f.second, f.admin, active.ID, "cancel-active", "Different reason", 409)
	requestTournamentCancellation(t, f.second, f.admin, active.ID, "different-request", reason, 409)

	for _, id := range []string{future.ID, active.ID} {
		var failure map[string]string
		roomTestRequest(t, ctx, f.second, http.MethodPost, "/v1/tournaments/"+id+"/entries", f.viewer.AccessToken,
			fmt.Sprintf("{\"character_id\":%q}", f.entrant.ID), 409, &failure)
		if failure["code"] != "tournament_canceled" {
			t.Fatalf("wrong cancel admission: %v", failure)
		}
	}
	if replay, err := f.writer.Tournaments.RecordAttempt(ctx, active.ID, f.entrant.ID, "verified-win", true); err != nil || replay != prior {
		t.Fatalf("original scoring receipt changed: %+v %v", replay, err)
	}
	if _, err := f.writer.Tournaments.RecordAttempt(ctx, active.ID, f.entrant.ID, "after-cancel", true); !errors.Is(err, tournaments.ErrCanceled) {
		t.Fatalf("late result recorded on canceled event: %v", err)
	}
	if _, err := f.reader.Tournaments.GrantAttempts(ctx, active.ID, f.entrant.ID, "after-cancel", 1); !errors.Is(err, tournaments.ErrCanceled) {
		t.Fatalf("grant attempt on canceled event: %v", err)
	}
	if err := f.reader.settlePendingRewards(ctx); err != nil {
		t.Fatal(err)
	}
	inventory, err := f.reader.Inventory(ctx, f.viewer.ID, f.entrant.ID)
	if err != nil || inventory.Currencies[GoldCurrency] != 5 {
		t.Fatalf("cancellation consumed ordinary room reward: %+v %v", inventory, err)
	}
	var modeWins uint64
	if err := f.reader.db.QueryRowContext(ctx, `SELECT wins FROM leaderboard_scores WHERE mode_key = $1 AND season_id = '' AND character_id = $2`,
		active.Mode, f.entrant.ID).Scan(&modeWins); err != nil || modeWins != 1 {
		t.Fatalf("cancellation consumed mode win: %d %v", modeWins, err)
	}

	f.at(future.EndsAt.Add(5 * time.Second))
	if err := f.writer.tournamentSettlement.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	var directory tournaments.Directory
	roomTestRequest(t, ctx, f.second, http.MethodGet, "/v1/tournaments?mode="+active.Mode, f.viewer.AccessToken, "", 200, &directory)
	if len(directory.Tournaments) != 1 {
		t.Fatalf("canceled instance vanished from history: %+v", directory)
	}
	historical := directory.Tournaments[0]
	if historical.CanceledAt == nil || !historical.CanceledAt.Equal(receipt.CanceledAt) || historical.SettledAt != nil ||
		historical.Winner != "" || !historical.StartsAt.Equal(active.StartsAt) || !historical.EndsAt.Equal(active.EndsAt) || historical.EntrantCount != 1 {
		t.Fatalf("cancellation rewrote tournament schedule or results: %+v", historical)
	}
	var board tournaments.RankPage
	roomTestRequest(t, ctx, f.second, http.MethodGet, "/v1/tournaments/"+active.ID+"/leaderboard", f.viewer.AccessToken, "", 200, &board)
	if len(board.Ranks) != 1 || board.Ranks[0].Wins != 1 || board.Ranks[0].AttemptsUsed != 1 {
		t.Fatalf("late reward changed canceled tournament history: %+v", board)
	}
	operatorBoard, err := f.reader.Tournaments.OperatorRanks(ctx, active.ID, f.entrant.ID, "", 1)
	if err != nil || operatorBoard.Editable || operatorBoard.HistoricalEditable || len(operatorBoard.Entries) != 1 {
		t.Fatalf("canceled history became editable or disappeared: %+v %v", operatorBoard, err)
	}
	inventory, err = f.reader.Inventory(ctx, f.viewer.ID, f.entrant.ID)
	if err != nil || inventory.Currencies[GoldCurrency] != 5 || len(inventory.Items) != 0 {
		t.Fatalf("unsettled championship payout was not fenced: %+v %v", inventory, err)
	}
	for _, item := range []struct{ id, actor, reason string }{
		{active.ID, f.admin.ID, reason},
		{future.ID, "runtime", "Cancel before opening"},
	} {
		var actor, recorded string
		var count int
		if err := f.reader.db.QueryRowContext(ctx, `SELECT min(actor_id), min(details->>'reason'), COUNT(*) FROM audit_log
			WHERE action = $1 AND target = $2 AND outcome = 'success'`, tournamentapp.CancelAction, item.id).
			Scan(&actor, &recorded, &count); err != nil || count != 1 || actor != item.actor || recorded != item.reason {
			t.Fatalf("wrong cancellation audit actor=%q reason=%q count=%d err=%v", actor, recorded, count, err)
		}
	}
}

func TestPostgresTournamentCancellationFencesLifecycleAndSettlement(t *testing.T) {
	f := newTournamentCancellationFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	now := f.now
	completeListener, heldListener := "complete-"+rand.Text(), "held-"+rand.Text()
	for _, listener := range []string{completeListener, heldListener} {
		if err := f.writer.RegisterTournamentLifecycleListener(ctx, listener); err != nil {
			t.Fatal(err)
		}
	}
	active := f.create(t, "Opening callback", now.Add(time.Second), now.Add(9*time.Second))
	f.at(active.StartsAt)
	if err := f.writer.Tournaments.EnqueueDueOpenings(ctx); err != nil {
		t.Fatal(err)
	}
	effect := func(work context.Context, tx *sql.Tx, event TournamentLifecycleEvent) error {
		return writeCompletedAudit(work, tx, "runtime", "fixture_lifecycle", event.TournamentID, event.ListenerKey)
	}
	first := lifecycleTestDispatcher(t, f.reader, map[string]TournamentLifecycleHandler{completeListener: effect})
	if ok, err := first.dispatchOne(ctx, tournamentLifecycleJob{active.ID, completeListener, tournaments.Opened}); !ok || err != nil {
		t.Fatalf("failed to commit initial opening callback: %v %v", ok, err)
	}
	waiting, release := make(chan struct{}), make(chan struct{})
	inFlight := lifecycleTestDispatcher(t, f.writer, map[string]TournamentLifecycleHandler{
		heldListener: func(work context.Context, tx *sql.Tx, event TournamentLifecycleEvent) error {
			if err := effect(work, tx, event); err != nil {
				return err
			}
			close(waiting)
			select {
			case <-release:
				return nil
			case <-work.Done():
				return work.Err()
			}
		},
	})
	job := tournamentLifecycleJob{active.ID, heldListener, tournaments.Opened}
	dispatched := make(chan error, 1)
	go func() {
		ok, err := inFlight.dispatchOne(ctx, job)
		if ok {
			err = errors.New("canceled opening committed")
		}
		dispatched <- err
	}()
	select {
	case <-waiting:
	case err := <-dispatched:
		t.Fatalf("opening callback did not start: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	receipt, err := f.reader.tournamentAdmin.CancelTrusted(ctx, active.ID, "Stop running callback")
	close(release)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.CanceledAt.IsZero() {
		t.Fatal("cancellation failed to win before uncommitted callback")
	}
	if err := <-dispatched; err != nil {
		t.Fatalf("canceled callback should roll back normally: %v", err)
	}
	recovery := lifecycleTestDispatcher(t, f.reader, map[string]TournamentLifecycleHandler{heldListener: effect})
	if jobs, err := recovery.due(ctx, 100); err != nil {
		t.Fatal(err)
	} else {
		for _, due := range jobs {
			if due.tournament == active.ID {
				t.Fatal("stand-in host resurrected canceled lifecycle work")
			}
		}
	}
	if ok, err := recovery.dispatchOne(ctx, job); ok || err != nil {
		t.Fatalf("stale candidate bypassed canceled state: %v %v", ok, err)
	}
	var committedEffect string
	if err := f.reader.db.QueryRowContext(ctx, `SELECT details #>> '{}' FROM audit_log
		WHERE action = 'fixture_lifecycle' AND target = $1`, active.ID).Scan(&committedEffect); err != nil || committedEffect != completeListener {
		t.Fatalf("committed opening award was lost or abandoned work leaked: %q %v", committedEffect, err)
	}
	var effects int
	if err := f.reader.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log
		WHERE action = 'fixture_lifecycle' AND target = $1`, active.ID).Scan(&effects); err != nil || effects != 1 {
		t.Fatalf("opening side effects: %d %v", effects, err)
	}

	cancelRacer := f.create(t, "Concurrent finish", now, now.Add(15*time.Second))
	if err := f.writer.tournamentPlayers.Enter(ctx, cancelRacer.ID, f.viewer.ID, f.entrant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.reader.Tournaments.RecordAttempt(ctx, cancelRacer.ID, f.entrant.ID, "rank-racer", true); err != nil {
		t.Fatal(err)
	}
	// The scheduled end has passed. Both hosts can claim the still-unsettled row.
	f.at(cancelRacer.EndsAt.Add(5 * time.Second))
	start := make(chan struct{})
	canceled, settled := make(chan error, 1), make(chan error, 1)
	go func() {
		<-start
		_, err := f.writer.tournamentAdmin.CancelTrusted(ctx, cancelRacer.ID, "Race finalizer")
		canceled <- err
	}()
	go func() {
		<-start
		settled <- f.reader.tournamentSettlement.Settle(ctx, cancelRacer.ID)
	}()
	close(start)
	cancelResult := <-canceled
	if err := <-settled; err != nil {
		t.Fatal(err)
	}
	if err := f.reader.settlePendingRewards(ctx); err != nil {
		t.Fatal(err)
	}
	instance, err := f.reader.Tournaments.Get(ctx, cancelRacer.ID)
	if err != nil {
		t.Fatal(err)
	}
	inventory, err := f.reader.Inventory(ctx, f.viewer.ID, f.entrant.ID)
	if err != nil {
		t.Fatal(err)
	}
	items := len(inventory.Items)
	switch {
	case cancelResult == nil:
		if instance.CanceledAt == nil || instance.SettledAt != nil || instance.Winner != "" || items != 0 || inventory.Currencies[GoldCurrency] != 0 {
			t.Fatalf("settled and canceled concurrently: %+v wallet=%+v", instance, inventory)
		}
	case errors.Is(cancelResult, tournaments.ErrSettled):
		if instance.CanceledAt != nil || instance.SettledAt == nil || instance.Winner != f.entrant.ID ||
			items != 1 || inventory.Currencies[GoldCurrency] != 70 {
			t.Fatalf("cancellation rolled back a committed winner: %+v wallet=%+v", instance, inventory)
		}
		requestTournamentCancellation(t, f.first, f.admin, cancelRacer.ID, "already-settled", "Past event", 409)
	default:
		t.Fatal(cancelResult)
	}
	if err := f.writer.tournamentSettlement.Settle(ctx, cancelRacer.ID); err != nil {
		t.Fatal(err)
	}
	nextInventory, err := f.writer.Inventory(ctx, f.viewer.ID, f.entrant.ID)
	if err != nil || nextInventory.Currencies[GoldCurrency] != inventory.Currencies[GoldCurrency] || len(nextInventory.Items) != items {
		t.Fatalf("settlement retry changed awards: %+v %v", nextInventory, err)
	}

	finished := f.create(t, "Already finalized", now, now.Add(30*time.Second))
	if err := f.writer.tournamentPlayers.Enter(ctx, finished.ID, f.viewer.ID, f.entrant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.reader.Tournaments.RecordAttempt(ctx, finished.ID, f.entrant.ID, "rank-final", true); err != nil {
		t.Fatal(err)
	}
	f.at(finished.EndsAt.Add(5 * time.Second))
	if err := f.writer.tournamentSettlement.Settle(ctx, finished.ID); err != nil {
		t.Fatal(err)
	}
	requestTournamentCancellation(t, f.second, f.admin, finished.ID, "cannot-cancel", "Already settled", 409)
	if _, err := f.reader.tournamentAdmin.CancelTrusted(ctx, finished.ID, "Retry irrelevant"); !errors.Is(err, tournaments.ErrSettled) {
		t.Fatalf("trusted cancellation accepted a settled tournament: %v", err)
	}
	if err := f.reader.settlePendingRewards(ctx); err != nil {
		t.Fatal(err)
	}
	prize, err := f.reader.Inventory(ctx, f.viewer.ID, f.entrant.ID)
	if err != nil || prize.Currencies[GoldCurrency] != inventory.Currencies[GoldCurrency]+70 ||
		len(prize.Items) != 1 || prize.Items[0].Key != "cancel-medal" || prize.Items[0].Quantity != int64(items+1) {
		t.Fatalf("canceling finished event modified prize: %+v %v", prize, err)
	}
}

func TestPostgresTournamentCancellationKeepsSeriesHistory(t *testing.T) {
	f := newTournamentCancellationFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	start := f.now.Add(time.Minute)
	series, err := f.writer.tournamentAdmin.CreateSeries(ctx, f.admin.ID, tournaments.SeriesDefinition{
		Key: "cancel-series-" + rand.Text(), Mode: "cancel-series-" + rand.Text(), Name: "Recurring cancellation",
		StartsAt: start, ResetSeconds: 60, DurationSeconds: 20, RewardGold: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	first := tournamentSeriesTestInstance(t, ctx, f.reader, series, start)
	canceled := requestTournamentCancellation(t, f.second, f.admin, first.ID, "cancel-period", "Skip one occurrence", 200)
	f.at(start)
	if err := f.reader.Tournaments.MaterializeDueSeries(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.writer.Tournaments.EnqueueDueOpenings(ctx); err != nil {
		t.Fatal(err)
	}
	var queued bool
	if err := f.reader.db.QueryRowContext(ctx, "SELECT open_event_queued FROM tournaments WHERE id = $1", first.ID).Scan(&queued); err != nil || queued {
		t.Fatalf("canceled planned opening was queued: %v %v", queued, err)
	}
	next := tournamentSeriesTestInstance(t, ctx, f.reader, series, start.Add(time.Minute))
	if next.ID == first.ID || next.CanceledAt != nil {
		t.Fatalf("canceling one occurrence also canceled its following occurrence: %+v", next)
	}
	f.at(next.StartsAt)
	if err := f.writer.tournamentPlayers.Enter(ctx, next.ID, f.viewer.ID, f.entrant.ID); err != nil {
		t.Fatal(err)
	}
	var history tournaments.InstancesPage
	roomTestRequest(t, ctx, f.second, http.MethodGet, "/v1/tournaments/series/"+series.Key+"/instances",
		f.viewer.AccessToken, "", 200, &history)
	foundFirst, foundNext := false, false
	for _, item := range history.Instances {
		switch {
		case item.StartsAt.Equal(first.StartsAt):
			if foundFirst || item.ID != first.ID || item.CanceledAt == nil || !item.CanceledAt.Equal(canceled.CanceledAt) {
				t.Fatalf("materialization replaced or duplicated the canceled instance: %+v", history)
			}
			foundFirst = true
		case item.ID == next.ID:
			if item.CanceledAt != nil || item.EntrantCount != 1 {
				t.Fatalf("following occurrence could not accept entrants: %+v", item)
			}
			foundNext = true
		}
	}
	if !foundFirst || !foundNext {
		t.Fatalf("series history missed expected occurrences: %+v", history)
	}
}

func TestPostgresTournamentCancellationAuditFailureRollsBack(t *testing.T) {
	f := newTournamentCancellationFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	instance := f.create(t, "Audit failure fixture", f.now.Add(time.Minute), f.now.Add(2*time.Minute))
	name := "tournament_cancel_failure_" + strings.ToLower(rand.Text())
	statement := fmt.Sprintf(`ALTER TABLE audit_log ADD CONSTRAINT %s CHECK
		(action <> 'cancel_tournament' OR target <> '%s')`, name, instance.ID)
	if _, err := f.writer.db.ExecContext(ctx, statement); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		work, done := context.WithTimeout(context.Background(), time.Second)
		defer done()
		if _, err := f.reader.db.ExecContext(work, "ALTER TABLE audit_log DROP CONSTRAINT IF EXISTS "+name); err != nil {
			t.Error(err)
		}
	})
	requestTournamentCancellation(t, f.first, f.admin, instance.ID, "same-cancel", "Audit must commit", 500)
	if _, err := f.reader.tournamentAdmin.CancelTrusted(ctx, instance.ID, "Trusted audit must commit"); err == nil {
		t.Fatal("trusted cancellation ignored its audit failure")
	}
	current, err := f.reader.Tournaments.Get(ctx, instance.ID)
	if err != nil || current.CanceledAt != nil {
		t.Fatalf("cancellation escaped its failed audit: %+v %v", current, err)
	}
	if _, err := f.reader.db.ExecContext(ctx, "ALTER TABLE audit_log DROP CONSTRAINT "+name); err != nil {
		t.Fatal(err)
	}
	requestTournamentCancellation(t, f.second, f.admin, instance.ID, "same-cancel", "Audit must commit", 200)
}
