package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
)

func TestPostgresTournamentLifecycleDeliveryAndSettlement(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	at := testPostgresRankClock(t, ctx, first, second)
	now := time.Date(2025, time.March, 1, 12, 0, 0, 0, time.UTC)
	at(now)
	winner, _, _ := tournamentSeriesTestCharacter(t, ctx, first, "Lifecycle winner")
	primary, observer, late := "primary-"+rand.Text(), "observer-"+rand.Text(), "late-"+rand.Text()
	for _, key := range []string{primary, observer} {
		if err := first.RegisterTournamentLifecycleListener(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	definition := tournaments.SeriesDefinition{Key: "hooks-" + rand.Text(), Mode: "hooks-mode-" + rand.Text(), Name: "Lifecycle contest",
		StartsAt: now.Add(5 * time.Second), DurationSeconds: 12, ResetSeconds: 30, MaxEntrants: 2, MaxAttempts: 3,
		RewardGold: 50, RewardItem: ItemStack{Key: "lifecycle-medal", Quantity: 1}}
	series, err := first.tournamentAdmin.CreateSeries(ctx, winner.AccountID, definition)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		clearTournamentSeriesTestData(t, second, series.ID)
		clean, done := context.WithTimeout(context.Background(), 2*time.Second)
		defer done()
		if _, err := second.db.ExecContext(clean, `DELETE FROM tournament_lifecycle_listeners WHERE listener_key IN ($1, $2, $3)`, primary, observer, late); err != nil {
			t.Error(err)
		}
	})
	one := tournamentSeriesTestInstance(t, ctx, second, series, definition.StartsAt)
	apply := func(ctx context.Context, tx *sql.Tx, event TournamentLifecycleEvent) error {
		if !ValidKey(event.OperationID, 64) || event.SeriesID != series.ID || event.Schedule.MaxEntrants != 2 ||
			event.Schedule.MaxAttempts != 3 || event.Schedule.RewardGold != 50 || event.Schedule.RewardItem != definition.RewardItem ||
			event.Series == nil || event.Series.Key != series.Key || event.Series.ResetSeconds != 30 || event.NextStartsAt == nil ||
			!event.NextStartsAt.Equal(event.Schedule.StartsAt.Truncate(30*time.Second).Add(30*time.Second)) {
			return fmt.Errorf("incomplete event %+v", event)
		}
		if event.Phase == tournaments.Opened {
			if event.Final != nil || !event.Boundary.Equal(event.Schedule.StartsAt) {
				return fmt.Errorf("incorrect opening event %+v", event)
			}
		} else {
			if event.Final == nil || !event.Boundary.Equal(event.Schedule.EndsAt) || !event.Final.SettledAt.After(event.Boundary) {
				return fmt.Errorf("incorrect closing event %+v", event)
			}
			standings, err := event.TopEntries(ctx, tx, 5)
			if err != nil {
				return err
			}
			if event.TournamentID == one.ID {
				if event.Final.Winner != winner.ID || event.Final.EntrantCount != 1 || len(standings) != 1 ||
					standings[0].Character != winner.ID || standings[0].Wins != 1 || standings[0].AttemptsUsed != 1 {
					return fmt.Errorf("callback saw incomplete settlement %+v %+v", event.Final, standings)
				}
			} else if event.Final.Winner != "" || len(standings) > 1 || len(standings) == 1 && standings[0].Wins != 0 {
				return fmt.Errorf("empty round kept standings from the prior round %+v %+v", event.Final, standings)
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO audit_log (actor_id, action, target, outcome, details)
			VALUES ($1, $2, $3, 'success', jsonb_build_object('tournament_id', $4::text, 'phase', $5::text))`, winner.AccountID, event.ListenerKey,
			event.OperationID, event.TournamentID, event.Phase)
		return err
	}
	peer := lifecycleTestDispatcher(t, second, map[string]TournamentLifecycleHandler{primary: apply, observer: apply, late: apply})
	assertTournamentLifecycleDispatch(t, ctx, peer, 8, 0)
	at(one.StartsAt)
	staged := make(chan error, 2)
	for _, host := range []*Store{first, second} {
		go func() { staged <- host.tournamentSettlement.Sweep(ctx) }()
	}
	for range 2 {
		if err := <-staged; err != nil {
			t.Fatal(err)
		}
	}
	assertTournamentLifecycleDispatch(t, ctx, peer, 8, 2)

	// A listener registered after opening receives only the end of this round.
	at(now.Add(10 * time.Second))
	if err := second.RegisterTournamentLifecycleListener(ctx, late); err != nil {
		t.Fatal(err)
	}
	assertTournamentLifecycleDispatch(t, ctx, peer, 8, 0)
	if err := second.tournamentPlayers.Enter(ctx, one.ID, winner.AccountID, winner.ID); err != nil {
		t.Fatal(err)
	}
	reward := RoomReward{ID: rand.Text(), Room: rand.Text(), Mode: definition.Mode, Source: "hook-test", CountWin: true,
		Epoch: 1, Tick: 1, Characters: []string{winner.ID}, Gold: 2, OccurredAt: now.Add(10 * time.Second)}
	stagePostgresRankTestReward(t, ctx, first, reward)
	at(one.EndsAt.Add(5 * time.Second))
	if err := second.tournamentSettlement.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	assertTournamentLifecycleDispatch(t, ctx, peer, 8, 0)
	if err := first.settlePendingRewards(ctx); err != nil {
		t.Fatal(err)
	}
	at(one.EndsAt.Add(10 * time.Second))
	if err := second.tournamentSettlement.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	assertTournamentLifecycleDispatch(t, ctx, peer, 8, 3)
	if err := first.settlePendingRewards(ctx); err != nil {
		t.Fatal(err)
	}
	if assets, err := second.Inventory(ctx, winner.AccountID, winner.ID); err != nil || assets.Currencies[GoldCurrency] != 52 ||
		len(assets.Items) != 1 || assets.Items[0] != definition.RewardItem {
		t.Fatalf("lifecycle modified the normal championship payout: %+v, %v", assets, err)
	}

	two := tournamentSeriesTestInstance(t, ctx, first, series, now.Add(30*time.Second))
	at(two.StartsAt)
	if err := first.Tournaments.EnqueueDueOpenings(ctx); err != nil {
		t.Fatal(err)
	}
	stalled, release := make(chan TournamentLifecycleEvent, 1), make(chan struct{})
	crashing, stop := context.WithCancel(ctx)
	defer stop()
	interrupted := lifecycleTestDispatcher(t, first, map[string]TournamentLifecycleHandler{
		primary: func(ctx context.Context, tx *sql.Tx, event TournamentLifecycleEvent) error {
			if err := apply(ctx, tx, event); err != nil {
				return err
			}
			stalled <- event
			select {
			case <-release:
				stop()
				return ctx.Err()
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	})
	done := make(chan error, 1)
	go func() { _, err := interrupted.Dispatch(crashing, 1); done <- err }()
	var original TournamentLifecycleEvent
	select {
	case original = <-stalled:
	case err := <-done:
		t.Fatalf("opening did not reserve its delivery: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if original.TournamentID != two.ID || original.Phase != tournaments.Opened {
		t.Fatalf("unexpected pending opening %+v", original)
	}
	// Platform admission still uses the tournament row while receipt is locked.
	if err := second.tournamentPlayers.Enter(ctx, two.ID, winner.AccountID, winner.ID); err != nil {
		t.Fatalf("opening listener locked admissions: %v", err)
	}
	assertTournamentLifecycleDispatch(t, ctx, peer, 8, 2)
	close(release)
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped host did not roll back its effect: %v", err)
	}
	var effects int
	if err := second.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE action = $1 AND target = $2`,
		primary, original.OperationID).Scan(&effects); err != nil || effects != 0 {
		t.Fatalf("canceled opening committed %d effects: %v", effects, err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := second.RegisterTournamentLifecycleListener(ctx, primary); err != nil {
		t.Fatal(err)
	}
	atPeer := testPostgresRankClock(t, ctx, second)
	atPeer(two.EndsAt.Add(5 * time.Second))
	if err := second.tournamentSettlement.Settle(ctx, two.ID); err != nil {
		t.Fatal(err)
	}
	var replayPhase []tournaments.Phase
	restarted := lifecycleTestDispatcher(t, second, map[string]TournamentLifecycleHandler{
		primary: func(ctx context.Context, tx *sql.Tx, event TournamentLifecycleEvent) error {
			replayPhase = append(replayPhase, event.Phase)
			if event.Phase == tournaments.Opened && event.OperationID != original.OperationID ||
				event.Phase == tournaments.Ended && event.OperationID == original.OperationID {
				return fmt.Errorf("unstable event identity %+v", event)
			}
			return apply(ctx, tx, event)
		},
	})
	assertTournamentLifecycleDispatch(t, ctx, restarted, 8, 1)
	assertTournamentLifecycleDispatch(t, ctx, restarted, 8, 1)
	assertTournamentLifecycleDispatch(t, ctx, restarted, 8, 0)
	if len(replayPhase) != 2 || replayPhase[0] != tournaments.Opened || replayPhase[1] != tournaments.Ended {
		t.Fatalf("end overtook the previous opening: %+v", replayPhase)
	}
	if err := second.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE action = $1 AND target = $2`,
		primary, original.OperationID).Scan(&effects); err != nil || effects != 1 {
		t.Fatalf("successful callback committed %d effects: %v", effects, err)
	}
	failure := errors.New("downstream database write rejected")
	failing := lifecycleTestDispatcher(t, second, map[string]TournamentLifecycleHandler{
		observer: func(ctx context.Context, tx *sql.Tx, event TournamentLifecycleEvent) error {
			if err := apply(ctx, tx, event); err != nil {
				return err
			}
			return failure
		},
	})
	if got, err := failing.Dispatch(ctx, 8); got != 0 || !errors.Is(err, failure) {
		t.Fatalf("failed settlement callback completed %d: %v", got, err)
	}
	assertTournamentLifecycleDispatch(t, ctx, peer, 8, 1)
	assertTournamentLifecycleDispatch(t, ctx, peer, 8, 0)
	atPeer(two.EndsAt.Add(10 * time.Second))
	assertTournamentLifecycleDispatch(t, ctx, peer, 8, 1)
	if err := second.Tournaments.MaterializeDueSeries(ctx); err != nil {
		t.Fatal(err)
	}
	third := tournamentSeriesTestInstance(t, ctx, second, series, now.Add(time.Minute))
	atPeer(third.EndsAt.Add(5 * time.Second))
	// A long outage missed the opening poll. Settling publishes both stages.
	if err := second.tournamentSettlement.Settle(ctx, third.ID); err != nil {
		t.Fatal(err)
	}
	assertTournamentLifecycleDispatch(t, ctx, peer, 8, 3)
	assertTournamentLifecycleDispatch(t, ctx, peer, 8, 3)
	assertTournamentLifecycleDispatch(t, ctx, peer, 8, 0)
}

func TestPostgresTournamentLifecycleOneOffCatchup(t *testing.T) {
	s := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	at := testPostgresRankClock(t, ctx, s)
	now := time.Now().UTC().Truncate(time.Second)
	at(now)
	owner, _, _ := tournamentSeriesTestCharacter(t, ctx, s, "One-off tournament")
	key := "one-off-" + rand.Text()
	if err := s.RegisterTournamentLifecycleListener(ctx, key); err != nil {
		t.Fatal(err)
	}
	instance, err := s.tournamentAdmin.Create(ctx, owner.AccountID, tournaments.Schedule{Mode: "one-off-" + rand.Text(), Name: "One-off tournament",
		StartsAt: now.Add(20 * time.Second), EndsAt: now.Add(40 * time.Second), RewardGold: 5})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		clean, done := context.WithTimeout(context.Background(), 2*time.Second)
		defer done()
		if _, err := s.db.ExecContext(clean, `DELETE FROM tournaments WHERE id = $1`, instance.ID); err != nil {
			t.Error(err)
		}
		if _, err := s.db.ExecContext(clean, `DELETE FROM tournament_lifecycle_listeners WHERE listener_key = $1`, key); err != nil {
			t.Error(err)
		}
	})
	var phases []tournaments.Phase
	d := lifecycleTestDispatcher(t, s, map[string]TournamentLifecycleHandler{
		key: func(_ context.Context, _ *sql.Tx, event TournamentLifecycleEvent) error {
			if event.TournamentID != instance.ID || event.SeriesID != "" || event.Series != nil || event.NextStartsAt != nil ||
				event.Schedule != instance.Schedule {
				return fmt.Errorf("wrong one-off lifecycle payload %+v", event)
			}
			phases = append(phases, event.Phase)
			return nil
		},
	})
	at(instance.EndsAt.Add(5 * time.Second))
	if err := s.tournamentSettlement.Settle(ctx, instance.ID); err != nil {
		t.Fatal(err)
	}
	assertTournamentLifecycleDispatch(t, ctx, d, 8, 1)
	assertTournamentLifecycleDispatch(t, ctx, d, 8, 1)
	if len(phases) != 2 || phases[0] != tournaments.Opened || phases[1] != tournaments.Ended {
		t.Fatalf("one-off tournament phases: %+v", phases)
	}
}

func lifecycleTestDispatcher(t *testing.T, store *Store, handlers map[string]TournamentLifecycleHandler) *TournamentLifecycleDispatcher {
	t.Helper()
	result, err := NewTournamentLifecycleDispatcher(store, handlers)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func assertTournamentLifecycleDispatch(t *testing.T, ctx context.Context, dispatcher *TournamentLifecycleDispatcher, limit, want int) {
	t.Helper()
	if got, err := dispatcher.Dispatch(ctx, limit); err != nil || got != want {
		t.Fatalf("lifecycle dispatch got %d, %v, want %d", got, err, want)
	}
}
