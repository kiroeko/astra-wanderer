package backend

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"strings"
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
	series, err := first.tournamentAdmin.CreateSeries(ctx, owner.AccountID, def)
	if err != nil || series.MaxEntrants != 2 || series.MaxAttempts != 1 {
		t.Fatalf("tournament quota missing: %+v, %v", series, err)
	}
	t.Cleanup(func() { clearTournamentSeriesTestData(t, first, series.ID) })
	one := tournamentSeriesTestInstance(t, ctx, second, series, base)
	two := tournamentSeriesTestInstance(t, ctx, first, series, base.Add(30*time.Second))
	if err := first.tournamentPlayers.Enter(ctx, one.ID, owner.AccountID, owner.ID); err != nil {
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
			joins <- joining{racer.who, racer.host.tournamentPlayers.Enter(ctx, one.ID, racer.who.AccountID, racer.who.ID)}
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
		if err := second.tournamentPlayers.Enter(ctx, one.ID, admitted.AccountID, admitted.ID); err != nil {
			t.Fatalf("idempotent re-entry into a full instance failed: %v", err)
		}
	}
	if one = tournamentSeriesTestInstance(t, ctx, first, series, base); one.EntrantCount != 2 || one.MaxEntrants != 2 || one.MaxAttempts != 1 {
		t.Fatalf("capacity receipt changed: %+v", one)
	}
	if _, err := second.tournamentPlayers.Entry(ctx, one.ID, b.who.AccountID, b.who.ID); !errors.Is(err, tournaments.ErrNotFound) {
		t.Fatalf("failed entrant obtained a tournament record: %v", err)
	}
	if _, err := second.Tournaments.GrantAttempts(ctx, one.ID, b.who.ID, "unjoined", 5); !errors.Is(err, tournaments.ErrNotFound) {
		t.Fatalf("granted attempts to an unjoined character: %v", err)
	}
	loss, err := first.Tournaments.RecordAttempt(ctx, one.ID, owner.ID, "first-loss", false)
	if err != nil || loss != (tournaments.Allowance{AttemptsUsed: 1, MaxAttempts: 1}) {
		t.Fatalf("non-scoring attempt did not use a slot: %+v, %v", loss, err)
	}
	if retry, err := second.Tournaments.RecordAttempt(ctx, one.ID, owner.ID, "first-loss", false); err != nil || retry != loss {
		t.Fatalf("cross-host loss retry consumed a new slot: %+v, %v", retry, err)
	}
	if _, err := second.Tournaments.RecordAttempt(ctx, one.ID, owner.ID, "first-loss", true); !errors.Is(err, tournaments.ErrConflict) {
		t.Fatalf("receipt ignored changed outcome: %v", err)
	}
	if _, err := second.Tournaments.RecordAttempt(ctx, one.ID, owner.ID, "over-quota", true); !errors.Is(err, tournaments.ErrAttemptsExhausted) {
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
		allowance tournaments.Allowance
		err       error
	}
	grants := make(chan receipt, 2)
	for _, host := range []*Store{first, second} {
		go func() {
			value, err := host.Tournaments.GrantAttempts(ctx, one.ID, owner.ID, "make-up", 1)
			grants <- receipt{value, err}
		}()
	}
	granted := tournaments.Allowance{AttemptsUsed: 1, MaxAttempts: 2, ExtraAttempts: 1}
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
	if err := second.tournamentPlayers.Enter(ctx, two.ID, b.who.AccountID, b.who.ID); err != nil {
		t.Fatalf("capacity did not reset on the next instance: %v", err)
	}
	if err := first.tournamentPlayers.Enter(ctx, two.ID, owner.AccountID, owner.ID); err != nil {
		t.Fatal(err)
	}
	assertTournamentAllowance(t, ctx, second, two.ID, owner, tournaments.Allowance{MaxAttempts: 1}, 0)
	if err := first.tournamentSettlement.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if current := tournamentSeriesTestInstance(t, ctx, second, series, one.StartsAt); current.SettledAt != nil {
		t.Fatal("settlement overtook a previously staged result")
	}
	if err := second.settlePendingRewards(ctx); err != nil {
		t.Fatal(err)
	}
	assertTournamentAllowance(t, ctx, first, one.ID, owner, tournaments.Allowance{AttemptsUsed: 2, MaxAttempts: 2, ExtraAttempts: 1}, 1)
	assertTournamentAllowance(t, ctx, second, two.ID, owner, tournaments.Allowance{MaxAttempts: 1}, 0)
	if prev, err := first.Tournaments.GrantAttempts(ctx, one.ID, owner.ID, "make-up", 1); err != nil || prev != granted {
		t.Fatalf("successful grant was no longer retryable after close: %+v, %v", prev, err)
	}
	if _, err := second.Tournaments.GrantAttempts(ctx, one.ID, owner.ID, "post-close", 1); !errors.Is(err, tournaments.ErrConflict) {
		t.Fatalf("new grant modified a closed instance: %v", err)
	}
	if _, err := second.Tournaments.RecordAttempt(ctx, one.ID, owner.ID, "direct-stale", true); !errors.Is(err, tournaments.ErrConflict) {
		t.Fatalf("new attempt modified a closed instance: %v", err)
	}

	// An independent room result and runtime submission race for the final
	// allowance. The winning write on either path is still one update.
	result := win(two.StartsAt)
	authority, room := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := first.Tournaments.RecordAttempt(ctx, two.ID, owner.ID, "second-direct", true)
		authority <- err
	}()
	go func() { room <- second.ApplyRoomReward(ctx, result) }()
	if err := <-authority; err != nil && !errors.Is(err, tournaments.ErrAttemptsExhausted) {
		t.Fatal(err)
	}
	if err := <-room; err != nil {
		t.Fatal(err)
	}
	assertTournamentAllowance(t, ctx, second, two.ID, owner, tournaments.Allowance{AttemptsUsed: 1, MaxAttempts: 1}, 1)
	if assets, err := first.Inventory(ctx, owner.AccountID, owner.ID); err != nil || assets.Currencies[GoldCurrency] != 15 {
		t.Fatalf("room reward receipts affected the wrong economy: %+v, %v", assets, err)
	}
	if ranks, err := second.Leaderboard(ctx, def.Mode, "", "", 1); err != nil || len(ranks.Entries) != 1 || ranks.Entries[0].Wins != 3 {
		t.Fatalf("tournament quotas changed ordinary mode ranking: %+v, %v", ranks, err)
	}
}

func assertTournamentAllowance(t *testing.T, ctx context.Context, host *Store, board string, character Character,
	allowance tournaments.Allowance, wins uint64) tournaments.Entry {
	t.Helper()
	entry, err := host.tournamentPlayers.Entry(ctx, board, character.AccountID, character.ID)
	if err != nil || entry.Allowance != allowance || entry.Wins != wins {
		t.Fatalf("tournament entry %+v, %v, want %+v with %d wins", entry, err, allowance, wins)
	}
	return entry
}

// An operator grant has both an idempotency receipt and an audit write.
// A failed audit must leave both the allowance and request key available.
func TestPostgresTournamentAttemptGrantAuditAcrossHosts(t *testing.T) {
	f := newTournamentCancellationFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	instance := f.create(t, "Audited attempt grant", f.now.Add(-time.Minute), f.now.Add(time.Minute))
	if err := f.writer.tournamentPlayers.Enter(ctx, instance.ID, f.viewer.ID, f.entrant.ID); err != nil {
		t.Fatal(err)
	}
	constraint := "attempt_grant_fixture_" + strings.ToLower(rand.Text())
	if _, err := f.writer.db.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE audit_log ADD CONSTRAINT %s
        CHECK (action <> 'grant_tournament_attempts' OR target <> '%s')`, constraint, instance.ID)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		work, done := context.WithTimeout(context.Background(), time.Second)
		defer done()
		if _, err := f.reader.db.ExecContext(work, "ALTER TABLE audit_log DROP CONSTRAINT IF EXISTS "+constraint); err != nil {
			t.Error(err)
		}
	})
	route := "/v1/admin/tournaments/" + instance.ID + "/attempts"
	body := fmt.Sprintf(`{"character_id":%q,"request_id":"grant-once","amount":2}`, f.entrant.ID)
	roomTestRequest(t, ctx, f.first, http.MethodPost, route, f.admin.AccessToken, body, http.StatusInternalServerError, nil)
	assertTournamentAllowance(t, ctx, f.reader, instance.ID, f.entrant, tournaments.Allowance{MaxAttempts: 5}, 0)
	if _, err := f.reader.db.ExecContext(ctx, "ALTER TABLE audit_log DROP CONSTRAINT "+constraint); err != nil {
		t.Fatal(err)
	}
	var grant, replay tournaments.Allowance
	roomTestRequest(t, ctx, f.second, http.MethodPost, route, f.admin.AccessToken, body, http.StatusOK, &grant)
	roomTestRequest(t, ctx, f.first, http.MethodPost, route, f.admin.AccessToken, body, http.StatusOK, &replay)
	if grant != (tournaments.Allowance{MaxAttempts: 7, ExtraAttempts: 2}) || replay != grant {
		t.Fatalf("expected one grant and its replay, got %+v / %+v", grant, replay)
	}
	assertTournamentAllowance(t, ctx, f.reader, instance.ID, f.entrant, grant, 0)
	var audits int
	if err := f.reader.db.QueryRowContext(ctx, `SELECT count(*) FROM audit_log
        WHERE action = 'grant_tournament_attempts' AND target = $1`, instance.ID).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("expected one audited grant, got %d: %v", audits, err)
	}
}
