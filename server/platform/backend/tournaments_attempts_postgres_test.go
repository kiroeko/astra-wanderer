package backend

import (
	"context"
	"crypto/rand"
	"errors"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
)

func TestPostgresTournamentCapacityAndAttemptFencing(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	at := testPostgresRankClock(t, ctx, first, second)
	base := time.Date(2025, time.March, 1, 0, 0, 0, 0, time.UTC)
	at(base)
	owner, _, _ := tournamentSeriesTestCharacter(t, ctx, first, "Entrant owner")
	friend, _, _ := tournamentSeriesTestCharacter(t, ctx, first, "Entrant friend")
	opponent, _, _ := tournamentSeriesTestCharacter(t, ctx, second, "Entrant contender")
	end := base.Add(2 * time.Minute)
	def := tournaments.SeriesDefinition{Key: "capacity-" + rand.Text(), Mode: "capacity-mode-" + rand.Text(), Name: "Capacity test",
		StartsAt: base, EndsAt: &end, ResetSeconds: 30, DurationSeconds: 12, RewardGold: 10, MaxEntrants: 2, MaxAttempts: 1}
	series, err := first.createTournamentSeries(ctx, owner.AccountID, def)
	if err != nil || series.MaxEntrants != 2 || series.MaxAttempts != 1 {
		t.Fatalf("tournament quota missing: %+v, %v", series, err)
	}
	t.Cleanup(func() { clearTournamentSeriesTestData(t, first, series.ID) })
	one := tournamentSeriesTestInstance(t, ctx, second, series, base)
	two := tournamentSeriesTestInstance(t, ctx, first, series, base.Add(30*time.Second))
	if err := first.enterTournament(ctx, one.ID, owner.AccountID, owner.ID); err != nil {
		t.Fatal(err)
	}
	type joining struct {
		who Character
		err error
	}
	joins := make(chan joining, 2)
	for _, racer := range []struct {
		host *Store
		who  Character
	}{{first, friend}, {second, opponent}} {
		go func() {
			joins <- joining{racer.who, racer.host.enterTournament(ctx, one.ID, racer.who.AccountID, racer.who.ID)}
		}()
	}
	a, b := <-joins, <-joins
	if a.err != nil {
		a, b = b, a
	}
	if a.err != nil || !errors.Is(b.err, tournaments.ErrFull) {
		t.Fatalf("last seat did not admit one entrant: %+v, %+v", a, b)
	}
	for _, admitted := range []Character{owner, a.who} {
		if err := second.enterTournament(ctx, one.ID, admitted.AccountID, admitted.ID); err != nil {
			t.Fatalf("idempotent re-entry into a full instance failed: %v", err)
		}
	}
	if one = tournamentSeriesTestInstance(t, ctx, first, series, base); one.EntrantCount != 2 || one.MaxEntrants != 2 || one.MaxAttempts != 1 {
		t.Fatalf("capacity receipt changed: %+v", one)
	}
	if _, err := second.tournamentEntry(ctx, one.ID, b.who.AccountID, b.who.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("failed entrant obtained a tournament record: %v", err)
	}
	if _, err := second.GrantTournamentAttempts(ctx, one.ID, b.who.ID, "unjoined", 5); !errors.Is(err, ErrNotFound) {
		t.Fatalf("granted attempts to an unjoined character: %v", err)
	}
	loss, err := first.RecordTournamentAttempt(ctx, one.ID, owner.ID, "first-loss", false)
	if err != nil || loss != (TournamentAllowance{AttemptsUsed: 1, MaxAttempts: 1}) {
		t.Fatalf("non-scoring attempt did not use a slot: %+v, %v", loss, err)
	}
	if retry, err := second.RecordTournamentAttempt(ctx, one.ID, owner.ID, "first-loss", false); err != nil || retry != loss {
		t.Fatalf("cross-host loss retry consumed a new slot: %+v, %v", retry, err)
	}
	if _, err := second.RecordTournamentAttempt(ctx, one.ID, owner.ID, "first-loss", true); !errors.Is(err, ErrConflict) {
		t.Fatalf("receipt ignored changed outcome: %v", err)
	}
	if _, err := second.RecordTournamentAttempt(ctx, one.ID, owner.ID, "over-quota", true); !errors.Is(err, ErrTournamentAttemptsExhausted) {
		t.Fatalf("authority skipped the cap: %v", err)
	}
	win := func(occurred time.Time) RoomReward {
		return RoomReward{ID: rand.Text(), Room: rand.Text(), Mode: def.Mode, Source: "quota-test", CountWin: true,
			Epoch: 1, Tick: 1, Gold: 5, Characters: []string{owner.ID}, OccurredAt: occurred}
	}
	suppressed := win(base)
	if err := second.ApplyRoomReward(ctx, suppressed); err != nil {
		t.Fatalf("tournament quota blocked the base room reward: %v", err)
	}
	entry := assertTournamentAllowance(t, ctx, first, one.ID, owner, loss, 0)
	if !entry.JoinedAt.Equal(base) {
		t.Fatalf("entry retry changed original join time: %+v", entry)
	}
	type receipt struct {
		allowance TournamentAllowance
		err       error
	}
	grants := make(chan receipt, 2)
	for _, host := range []*Store{first, second} {
		go func() {
			value, err := host.GrantTournamentAttempts(ctx, one.ID, owner.ID, "make-up", 1)
			grants <- receipt{value, err}
		}()
	}
	granted := TournamentAllowance{AttemptsUsed: 1, MaxAttempts: 2, ExtraAttempts: 1}
	for range 2 {
		if answer := <-grants; answer.err != nil || answer.allowance != granted {
			t.Fatalf("duplicate additive request changed allowance: %+v", answer)
		}
	}
	if err := first.ApplyRoomReward(ctx, suppressed); err != nil {
		t.Fatal(err)
	}
	assertTournamentAllowance(t, ctx, second, one.ID, owner, granted, 0)

	late := win(one.EndsAt.Add(-time.Second))
	at(late.OccurredAt)
	stagePostgresRankTestReward(t, ctx, first, late)
	at(two.StartsAt)
	if err := second.enterTournament(ctx, two.ID, b.who.AccountID, b.who.ID); err != nil {
		t.Fatalf("capacity did not reset on the next instance: %v", err)
	}
	if err := first.enterTournament(ctx, two.ID, owner.AccountID, owner.ID); err != nil {
		t.Fatal(err)
	}
	assertTournamentAllowance(t, ctx, second, two.ID, owner, TournamentAllowance{MaxAttempts: 1}, 0)
	if err := first.settleTournaments(ctx); err != nil {
		t.Fatal(err)
	}
	if current := tournamentSeriesTestInstance(t, ctx, second, series, one.StartsAt); current.SettledAt != nil {
		t.Fatal("settlement overtook a previously staged result")
	}
	if err := second.settlePendingRewards(ctx); err != nil {
		t.Fatal(err)
	}
	assertTournamentAllowance(t, ctx, first, one.ID, owner, TournamentAllowance{AttemptsUsed: 2, MaxAttempts: 2, ExtraAttempts: 1}, 1)
	assertTournamentAllowance(t, ctx, second, two.ID, owner, TournamentAllowance{MaxAttempts: 1}, 0)
	if prev, err := first.GrantTournamentAttempts(ctx, one.ID, owner.ID, "make-up", 1); err != nil || prev != granted {
		t.Fatalf("successful grant was no longer retryable after close: %+v, %v", prev, err)
	}
	if _, err := second.GrantTournamentAttempts(ctx, one.ID, owner.ID, "post-close", 1); !errors.Is(err, ErrConflict) {
		t.Fatalf("new grant modified a closed instance: %v", err)
	}
	if _, err := second.RecordTournamentAttempt(ctx, one.ID, owner.ID, "direct-stale", true); !errors.Is(err, ErrConflict) {
		t.Fatalf("new attempt modified a closed instance: %v", err)
	}

	// An independent room result and runtime submission race for the final
	// allowance. The winning write on either path is still one update.
	result := win(two.StartsAt)
	authority, room := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := first.RecordTournamentAttempt(ctx, two.ID, owner.ID, "second-direct", true)
		authority <- err
	}()
	go func() { room <- second.ApplyRoomReward(ctx, result) }()
	if err := <-authority; err != nil && !errors.Is(err, ErrTournamentAttemptsExhausted) {
		t.Fatal(err)
	}
	if err := <-room; err != nil {
		t.Fatal(err)
	}
	assertTournamentAllowance(t, ctx, second, two.ID, owner, TournamentAllowance{AttemptsUsed: 1, MaxAttempts: 1}, 1)
	if assets, err := first.Inventory(ctx, owner.AccountID, owner.ID); err != nil || assets.Currencies[GoldCurrency] != 15 {
		t.Fatalf("room reward receipts affected the wrong economy: %+v, %v", assets, err)
	}
	if ranks, err := second.Leaderboard(ctx, def.Mode, "", "", 1); err != nil || len(ranks.Entries) != 1 || ranks.Entries[0].Wins != 3 {
		t.Fatalf("tournament quotas changed ordinary mode ranking: %+v, %v", ranks, err)
	}
}

func assertTournamentAllowance(t *testing.T, ctx context.Context, host *Store, board string, character Character,
	allowance TournamentAllowance, wins uint64) TournamentEntry {
	t.Helper()
	entry, err := host.tournamentEntry(ctx, board, character.AccountID, character.ID)
	if err != nil || entry.TournamentAllowance != allowance || entry.Wins != wins {
		t.Fatalf("tournament entry %+v, %v, want %+v with %d wins", entry, err, allowance, wins)
	}
	return entry
}
