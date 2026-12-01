package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresScoreboardResetDispatchIsFencedAndAtomic(t *testing.T) {
	writer, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	advance := testPostgresRankClock(t, ctx, writer, peer)
	boundary := time.Date(2025, time.February, 1, 0, 0, 0, 0, time.UTC)
	advance(boundary.Add(-time.Second))
	account, err := writer.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), DisplayName: "Settlement actor", Password: rand.Text()}, Player)
	if err != nil {
		t.Fatal(err)
	}
	character, err := writer.CreateCharacter(ctx, account.ID, "Settlement winner", "test", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	board, err := writer.Scoreboards.Create(ctx, scoreboards.Definition{Key: "reset-" + rand.Text(), Name: "Settlement", ResetSeconds: 10})
	if err != nil {
		t.Fatal(err)
	}
	awardKey, reportKey := "award-"+rand.Text(), "report-"+rand.Text()
	for _, key := range []string{awardKey, reportKey} {
		if err := writer.Scoreboards.RegisterResetListener(ctx, board.ID, key); err != nil {
			t.Fatal(err)
		}
	}
	record := func(ctx context.Context, tx *sql.Tx, reset scoreboards.Reset, key string) error {
		if reset.Board.ID != board.ID || !reset.ClosedWindow.Closed || reset.ClosedWindow.EndsAt == nil ||
			!reset.ClosedWindow.EndsAt.Equal(reset.NextWindow.StartsAt) || reset.NextWindow.ID != reset.ClosedWindow.ID+1 {
			return fmt.Errorf("inconsistent reset event %+v", reset)
		}
		if reset.ClosedWindow.ID == 1 {
			entries, err := reset.TopEntries(ctx, tx, 2)
			if err != nil {
				return err
			}
			if len(entries) != 1 || entries[0].ParticipantID != character.ID || entries[0].Score != 900 ||
				entries[0].Secondary != 0 || entries[0].Revision != 1 || entries[0].Rank != 1 || entries[0].Submissions != 1 {
				return fmt.Errorf("settlement missed a final score: %+v", entries)
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO audit_log (actor_id, action, target, outcome, details)
			VALUES ($1, $2, $3, 'success', '{}')`, account.ID, key, fmt.Sprintf("%s/%d", board.ID, reset.ClosedWindow.ID))
		return err
	}
	count := func(key string, window uint64, want int) {
		t.Helper()
		var total int
		err := peer.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE action = $1 AND target = $2`, key,
			fmt.Sprintf("%s/%d", board.ID, window)).Scan(&total)
		if err != nil || total != want {
			t.Fatalf("committed effects for %s/%d: %d, %v, want %d", key, window, total, err, want)
		}
	}
	writeAward := func(ctx context.Context, tx *sql.Tx, reset scoreboards.Reset) error {
		return record(ctx, tx, reset, awardKey)
	}
	writeReport := func(ctx context.Context, tx *sql.Tx, reset scoreboards.Reset) error {
		return record(ctx, tx, reset, reportKey)
	}
	started, release := make(chan struct{}), make(chan struct{})
	simulatedFailure := errors.New("settlement interrupted before commit")
	first := newScoreboardResetTestDispatcher(t, writer, map[string]scoreboards.ResetHandler{
		awardKey: func(ctx context.Context, tx *sql.Tx, reset scoreboards.Reset) error {
			if err := writeAward(ctx, tx, reset); err != nil {
				return err
			}
			close(started)
			select {
			case <-release:
				return simulatedFailure
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	})
	second := newScoreboardResetTestDispatcher(t, peer, map[string]scoreboards.ResetHandler{awardKey: writeAward, reportKey: writeReport})
	assertScoreboardResetDispatch(t, ctx, second, 4, 0)

	// Hold the same shared board lock used by score writers. This score was
	// accepted before reset but has not committed when the peer sees it due.
	scoreTx, err := writer.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer scoreTx.Rollback()
	if err := scoreTx.QueryRowContext(ctx, `SELECT id FROM scoreboards WHERE id = $1 FOR SHARE`, board.ID).Scan(&board.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := scoreTx.ExecContext(ctx, `INSERT INTO scoreboard_entries (board_id, window_id, participant_id, score, secondary_score, submissions)
		VALUES ($1, 1, $2, 900, 0, 1)`, board.ID, character.ID); err != nil {
		t.Fatal(err)
	}
	setPostgresRankTestTime(t, ctx, peer, boundary)
	assertScoreboardResetDispatch(t, ctx, second, 4, 0)
	if err := scoreTx.Commit(); err != nil {
		t.Fatal(err)
	}
	advance(boundary)
	// Amend the published result while both listeners are pending. Their
	// retries and first deliveries must keep using the original settlement.
	if _, err := writer.db.ExecContext(ctx, `UPDATE scoreboard_entries
		SET historical_score = 10, historical_secondary_score = 5, historical_revision = 2
		WHERE board_id = $1 AND window_id = 1 AND participant_id = $2`, board.ID, character.ID); err != nil {
		t.Fatal(err)
	}
	corrected, err := peer.Scoreboards.Entries(ctx, board.Key, new(uint64(1)), "", 2)
	if err != nil || len(corrected.Entries) != 1 || corrected.Entries[0].Score != 10 ||
		corrected.Entries[0].Secondary != 5 || corrected.Entries[0].Revision != 2 {
		t.Fatalf("historical correction missing from published view: %+v (%v)", corrected, err)
	}
	if _, err := writer.db.ExecContext(ctx, `UPDATE scoreboard_entries
		SET historical_hidden = TRUE, historical_revision = 3
		WHERE board_id = $1 AND window_id = 1 AND participant_id = $2`, board.ID, character.ID); err != nil {
		t.Fatal(err)
	}
	hidden, err := peer.Scoreboards.Entries(ctx, board.Key, new(uint64(1)), "", 2)
	if err != nil || len(hidden.Entries) != 0 {
		t.Fatalf("historical hide left a published entry: %+v (%v)", hidden, err)
	}
	result := make(chan error, 1)
	go func() {
		n, err := first.Dispatch(ctx, 1)
		if n != 0 || !errors.Is(err, simulatedFailure) {
			result <- fmt.Errorf("failing dispatch completed %d: %v", n, err)
			return
		}
		result <- nil
	}()
	select {
	case <-started:
	case err := <-result:
		t.Fatalf("callback never acquired its transaction: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	assertScoreboardResetDispatch(t, ctx, second, 4, 0)
	count(awardKey, 1, 0)
	close(release)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	count(awardKey, 1, 0)
	if err := peer.Scoreboards.RegisterResetListener(ctx, board.ID, awardKey); err != nil {
		t.Fatal(err)
	}
	advance(boundary.Add(time.Second))
	assertScoreboardResetDispatch(t, ctx, second, 3, 1)
	count(reportKey, 1, 1)
	count(awardKey, 1, 0)
	advance(boundary.Add(5 * time.Second))
	assertScoreboardResetDispatch(t, ctx, second, 4, 1)
	count(awardKey, 1, 1)
	assertScoreboardResetDispatch(t, ctx, second, 4, 0)

	advance(boundary.Add(31 * time.Second))
	assertScoreboardResetDispatch(t, ctx, second, 3, 3)
	assertScoreboardResetDispatch(t, ctx, second, 4, 3)
	assertScoreboardResetDispatch(t, ctx, second, 4, 0)
	for id := uint64(1); id <= 4; id++ {
		count(awardKey, id, 1)
		count(reportKey, id, 1)
	}
	if err := writer.Scoreboards.Delete(ctx, board.ID); err != nil {
		t.Fatal(err)
	}
	var listeners int
	if err := peer.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM scoreboard_reset_listeners WHERE board_id = $1`, board.ID).Scan(&listeners); err != nil || listeners != 0 {
		t.Fatalf("retired board kept %d reset listeners: %v", listeners, err)
	}
}

func TestPostgresScoreboardResetCalendarRecoversAfterHostCancellation(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	advance := testPostgresRankClock(t, ctx, first, second)
	advance(time.Date(2024, time.January, 30, 1, 0, 0, 0, time.UTC))
	definition := scoreboards.Definition{Key: "calendar-reset-" + rand.Text(), Name: "Calendar reset", ResetCron: "@monthly"}
	board, err := first.Scoreboards.Create(ctx, definition)
	if err != nil {
		t.Fatal(err)
	}
	listenerKey := "calendar-" + rand.Text()
	if err := first.Scoreboards.RegisterResetListener(ctx, board.ID, listenerKey); err != nil {
		t.Fatal(err)
	}
	operator, err := first.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), DisplayName: "Reset actor", Password: rand.Text()}, Player)
	if err != nil {
		t.Fatal(err)
	}
	advance(time.Date(2024, time.April, 1, 0, 0, 0, 0, time.UTC))
	apply := func(ctx context.Context, tx *sql.Tx, reset scoreboards.Reset) error {
		if reset.Board.ID != board.ID || !reset.ClosedWindow.Closed || reset.ClosedWindow.EndsAt == nil ||
			!reset.ClosedWindow.EndsAt.Equal(reset.NextWindow.StartsAt) {
			return fmt.Errorf("incorrect calendar reset %+v", reset)
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO audit_log (actor_id, action, target, outcome, details)
			VALUES ($1, $2, $3, 'success', '{}')`, operator.ID, listenerKey, reset.ClosedWindow.EndsAt.Format(time.DateOnly))
		return err
	}
	hostContext, stopHost := context.WithCancel(ctx)
	defer stopHost()
	interrupted := newScoreboardResetTestDispatcher(t, first, map[string]scoreboards.ResetHandler{
		listenerKey: func(ctx context.Context, tx *sql.Tx, reset scoreboards.Reset) error {
			if err := apply(ctx, tx, reset); err != nil {
				return err
			}
			stopHost()
			return ctx.Err()
		},
	})
	if n, err := interrupted.Dispatch(hostContext, 1); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled host completed %d: %v", n, err)
	}
	var effects int
	if err := second.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE action = $1`, listenerKey).Scan(&effects); err != nil || effects != 0 {
		t.Fatalf("canceled host committed %d effects: %v", effects, err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	restarted := newScoreboardResetTestDispatcher(t, second, map[string]scoreboards.ResetHandler{listenerKey: apply})
	api := newScoreboardHTTPTestAPI(t, second, "settlement-replacement", restarted)
	loopCtx, stopLoop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		api.RunScoreboardResets(loopCtx)
	}()
	defer func() {
		stopLoop()
		<-done
	}()
	check := time.NewTicker(20 * time.Millisecond)
	defer check.Stop()
	for effects < 3 {
		select {
		case <-ctx.Done():
			t.Fatalf("replacement host only committed %d calendar windows: %v", effects, ctx.Err())
		case <-check.C:
			if err := second.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE action = $1`, listenerKey).Scan(&effects); err != nil {
				t.Fatal(err)
			}
		}
	}
	stopLoop()
	<-done
	assertScoreboardResetDispatch(t, ctx, restarted, 2, 0)
	for _, day := range []string{"2024-02-01", "2024-03-01", "2024-04-01"} {
		if err := second.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE action = $1 AND target = $2`, listenerKey,
			day).Scan(&effects); err != nil || effects != 1 {
			t.Fatalf("calendar boundary %s settled %d times: %v", day, effects, err)
		}
	}
}

func newScoreboardResetTestDispatcher(t *testing.T, host *Store, handlers map[string]scoreboards.ResetHandler) *scoreboards.ResetDispatcher {
	t.Helper()
	dispatcher, err := scoreboards.NewResetDispatcher(host.Scoreboards, handlers)
	if err != nil {
		t.Fatal(err)
	}
	return dispatcher
}

func assertScoreboardResetDispatch(t *testing.T, ctx context.Context, dispatcher *scoreboards.ResetDispatcher, limit, want int) {
	t.Helper()
	if done, err := dispatcher.Dispatch(ctx, limit); err != nil || done != want {
		t.Fatalf("dispatch with limit %d completed %d, %v, want %d", limit, done, err, want)
	}
}
