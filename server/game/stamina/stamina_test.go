package stamina

import (
	"testing"
	"time"
)

func TestStaminaRegenerationUsesElapsedTimeAndPhaseBoundaries(t *testing.T) {
	start := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	rules := DefaultRules()
	state := Snapshot{SettledAt: start}
	if got := rules.settle(state, start.Add(216*time.Second-time.Millisecond)); got.Balance != 0 {
		t.Fatalf("awarded before the next point: %+v", got)
	}
	partial := rules.settle(state, start.Add(120*time.Second))
	if next := rules.view(partial).NextRecoveryAt; next == nil || !next.Equal(start.Add(216*time.Second)) {
		t.Fatalf("fractional progress was lost: %+v", next)
	}
	if got := rules.settle(partial, start.Add(216*time.Second)); got.Balance != 1 || got.Progress != 0 {
		t.Fatalf("elapsed time did not produce the point: %+v", got)
	}
	if got := rules.settle(state, start.Add(24*time.Hour)); got.Balance != 300 || got.Progress != 0 {
		t.Fatalf("natural cap was bypassed offline: %+v", got)
	}
	rules.Phases = []Phase{{StartsAt: start.Add(time.Hour), Rate: Rate{NaturalCap: 350, DailyRecovery: 480}}}
	capped := Snapshot{Balance: 300, SettledAt: start}
	if got := rules.settle(capped, start.Add(63*time.Minute)); got.Balance != 301 {
		t.Fatalf("policy change recovered time from the old capped phase: %+v", got)
	}
	capped.Balance = 400
	if got := rules.settle(capped, start.Add(24*time.Hour)); got.Balance != 400 || got.Progress != 0 {
		t.Fatalf("natural recovery changed overcap stamina: %+v", got)
	}
}
