package backend

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func TestMatchWaitStageValidationAndOwnership(t *testing.T) {
	zero, two := 0, 2
	schedule := []MatchWaitStage{
		{PreferredPlayers: 4, MaxLevelGap: &zero},
		{AfterSeconds: 10, PreferredPlayers: 3, MaxLevelGap: &two},
		{AfterSeconds: 20},
	}
	if err := ValidateMatchWaitStages(schedule, 4); err != nil {
		t.Fatal(err)
	}
	for name, invalid := range map[string][]MatchWaitStage{
		"late first stage": {{AfterSeconds: 1}},
		"duplicate time":   {{}, {}},
		"decreasing time":  {{}, {AfterSeconds: 10}, {AfterSeconds: 9}},
		"unreachable time": {{}, {AfterSeconds: 3601}},
		"capacity":         {{PreferredPlayers: 5}},
		"increasing seats": {{PreferredPlayers: 3}, {AfterSeconds: 1, PreferredPlayers: 4}},
		"negative gap":     {{MaxLevelGap: new(-1)}},
		"smaller gap":      {{MaxLevelGap: &two}, {AfterSeconds: 1, MaxLevelGap: &zero}},
		"new gap":          {{}, {AfterSeconds: 1, MaxLevelGap: &two}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := ValidateMatchWaitStages(invalid, 4); !errors.Is(err, ErrInvalid) {
				t.Fatalf("got %v, want invalid stage error", err)
			}
		})
	}
	owned := cloneMatchWaitStages(schedule)
	schedule[0].PreferredPlayers = 1
	zero = 8
	if owned[0].PreferredPlayers != 4 || *owned[0].MaxLevelGap != 0 {
		t.Fatalf("caller mutation changed registered stage: %+v", owned[0])
	}
}

func TestMatchWaitStagesApplyToEveryTicket(t *testing.T) {
	now := time.Unix(100, 0)
	old := queuedParty("old", 1, 2, now.Add(-30*time.Second))
	young := queuedParty("young", 1, 2, now.Add(-7*time.Second))
	young.Data.LowLevel, young.Data.HighLevel = 7, 7
	queue := []*matchmaking.Ticket{old, young}
	check := func(now time.Time, policy MatchPolicy, want bool) {
		t.Helper()
		result, err := searchMatch(t.Context(), queue, 4, now, policy, 0)
		if err != nil || want && !slices.Equal(result.group, queue) || !want && len(result.group) != 0 {
			t.Fatalf("young ticket age %s returned %v, error %v, wanted match %v", now.Sub(young.Created), result.group, err, want)
		}
	}
	check(now, MatchPolicy{}, false)
	check(now.Add(time.Second), MatchPolicy{}, true)
	custom := MatchPolicy{WaitStages: []MatchWaitStage{
		{PreferredPlayers: 4, MaxLevelGap: new(0)},
		{AfterSeconds: 10, PreferredPlayers: 2, MaxLevelGap: new(1)},
		{AfterSeconds: 20},
	}}
	check(now.Add(3*time.Second), custom, false) // Young ticket's smaller room still requires a narrower level range.
	check(now.Add(13*time.Second), custom, true)
	old.Data.Request.MaxLevelGap = 1
	check(now.Add(13*time.Second), custom, false)
	old.Data.Request.MaxLevelGap = 0
	old.Data.Request.MinPlayers = 3
	check(now.Add(13*time.Second), custom, false)
}

func TestMatchWaitStageChecksFullGroupAndPremadeLevels(t *testing.T) {
	now := time.Unix(100, 0)
	policy := MatchPolicy{WaitStages: []MatchWaitStage{
		{PreferredPlayers: 3, MaxLevelGap: new(1)},
		{AfterSeconds: 10},
	}}
	low := queuedParty("low", 1, 3, now.Add(-20*time.Second))
	low.Data.LowLevel, low.Data.HighLevel = 4, 4
	high := queuedParty("high", 1, 3, now.Add(-11*time.Second))
	high.Data.LowLevel, high.Data.HighLevel = 6, 6
	middle := queuedParty("middle", 1, 3, now)
	premade := queuedParty("premade", 3, 3, now)
	premade.Data.LowLevel, premade.Data.HighLevel = 4, 6
	for _, queue := range [][]*matchmaking.Ticket{{low, high, middle}, {premade}} {
		strict, err := searchMatch(t.Context(), queue, 3, now, policy, 0)
		if err != nil || len(strict.group) != 0 {
			t.Fatalf("group exceeded an active stage's level gap: %v, %v", strict.group, err)
		}
		wide, err := searchMatch(t.Context(), queue, 3, now.Add(10*time.Second), policy, 0)
		if err != nil || !slices.Equal(wide.group, queue) {
			t.Fatalf("group disappeared after its own stage widened: %v, %v", wide.group, err)
		}
	}
}

func TestMatchSearchCancellationDiscardsCompatibleGroup(t *testing.T) {
	now := time.Unix(100, 0)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	queue := []*matchmaking.Ticket{queuedParty("first", 1, 2, now), queuedParty("second", 1, 2, now)}
	policy := MatchPolicy{Compare: func(context.Context, MatchTicketView, MatchGroupView) bool {
		cancel()
		return true
	}}
	result, err := searchMatch(ctx, queue, 2, now, policy, 0)
	if !errors.Is(err, context.Canceled) || len(result.group) != 0 || result.resume != nil {
		t.Fatalf("canceled search returned progress: %+v, %v", result, err)
	}
}

func TestMatchSearchContinuesAfterResponsiveCompareUsesItsBudget(t *testing.T) {
	now := time.Unix(100, 0)
	queue := make([]*matchmaking.Ticket, 24)
	for i := range queue {
		queue[i] = queuedParty(fmt.Sprintf("ticket-%02d", i), 1, 2, now)
	}
	result, err := searchMatch(t.Context(), queue, 2, now, MatchPolicy{Compare: func(context.Context, MatchTicketView, MatchGroupView) bool {
		time.Sleep(10 * time.Millisecond)
		return false
	}}, 0)
	if err != nil || len(result.group) != 0 || result.resume == nil || result.resume.Index(queue) == 0 {
		t.Fatalf("slow cooperative comparison lost its resume position: %+v / %v", result, err)
	}
}

func TestMatchSearchSweepContinuesPastIncompatibleHead(t *testing.T) {
	now := time.Unix(100, 0)
	queue := incompatibleMatchPairs(now, 8, 1016)
	for i := range 8 {
		party := queuedParty(fmt.Sprintf("ready-%d", i), 1, 8, now)
		party.Data.Request.Region = "west"
		queue = append(queue, party)
	}
	start := 0
	for pass := 0; pass < len(queue); pass++ {
		result, err := searchMatch(t.Context(), queue, 8, now, MatchPolicy{}, start)
		if err != nil {
			t.Fatal(err)
		}
		if len(result.group) != 0 {
			if pass == 0 || !slices.Equal(result.group, queue[1016:]) {
				t.Fatalf("unexpected match in pass %d: %v", pass, result.group)
			}
			return
		}
		if result.resume == nil || result.resume.Index(queue) <= start {
			t.Fatalf("bounded pass %d failed to leave later FIFO work: %+v", pass, result.resume)
		}
		start = result.resume.Index(queue)
	}
	t.Fatal("queue tail never received a search turn")
}

func TestMatchSearchKeepsLegalPartialGroupWhenFullSearchRunsOutOfWork(t *testing.T) {
	now := time.Unix(100, 0)
	queue := incompatibleMatchPairs(now.Add(-8*time.Second), 2, 1024)
	result, err := searchMatch(t.Context(), queue, 8, now, MatchPolicy{}, 0)
	if err != nil || !slices.Equal(result.group, queue[:2]) {
		t.Fatalf("lost the oldest legal partial match while searching for a full group: %v, %v", result.group, err)
	}
}

func incompatibleMatchPairs(created time.Time, minimum, size int) []*matchmaking.Ticket {
	queue := make([]*matchmaking.Ticket, size)
	for i := range queue {
		party := queuedParty(fmt.Sprintf("pair-%04d", i), 1, minimum, created)
		key := "a"
		if i%2 == 1 {
			key = "b"
		}
		limit := float64(i + 1)
		party.Data.Request.NumericProperties = matchmaking.NumericProperties{"a": 0, "b": 0, key: limit}
		party.Data.Request.NumericFilters = map[string]matchmaking.NumericRange{key: {Max: &limit}}
		queue[i] = party
	}
	return queue
}
