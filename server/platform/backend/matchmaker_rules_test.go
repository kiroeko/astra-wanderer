package backend

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func TestMatchCompareAddsConstraintsToTheStockSearch(t *testing.T) {
	now := time.Unix(100, 0)
	a := queuedParty("first", 1, 3, now)
	b := queuedParty("second", 1, 3, now)
	c := queuedParty("third", 1, 3, now)
	b.Data.Request.Labels = map[string]string{"phase": "different"}
	tickets := []*matchmaking.Ticket{a, b, c}
	var pairs int
	var grouped []string
	compare := func(_ context.Context, candidate MatchTicketView, group MatchGroupView) bool {
		if candidate.ID == b.ID || group.Ticket(0).ID == b.ID {
			t.Fatal("a stock-incompatible ticket reached the custom comparison")
		}
		pairs++
		return true
	}
	if got := choosePolicyMatch(t.Context(), tickets, 3, now, compare); len(got) != 0 || pairs != 0 {
		t.Fatal("an impossible stock-compatible group reached custom comparison")
	}
	b.Data.Request.Labels = nil
	compare = func(_ context.Context, candidate MatchTicketView, group MatchGroupView) bool {
		if candidate.ID == c.ID {
			for i := range group.Len() {
				grouped = append(grouped, group.Ticket(i).ID)
			}
		}
		return true
	}
	if got := choosePolicyMatch(t.Context(), tickets, 3, now, compare); !slices.Equal(got, tickets) ||
		!slices.Equal(grouped, []string{"first", "second"}) {
		t.Fatalf("custom comparison did not receive the whole partial group: %v %v", got, grouped)
	}
}

func queuedParty(id string, players, minimum int, created time.Time) *matchmaking.Ticket {
	return &matchmaking.Ticket{ID: id, Created: created, Data: matchmaking.TicketData{
		Request: matchmaking.Request{Region: "east", MinPlayers: minimum}, Members: make([]admission.Member, players),
		LowLevel: 5, HighLevel: 5,
	}}
}

func TestMatchSelectionSkipsPartyThatBlocksFullRoom(t *testing.T) {
	now := time.Unix(100, 0)
	a := queuedParty("first-four", 4, 8, now)
	b := queuedParty("solo", 1, 8, now)
	c := queuedParty("second-four", 4, 8, now)
	d := queuedParty("third-four", 4, 8, now)
	queue := []*matchmaking.Ticket{a, b, c, d}
	for _, pool := range [][]*matchmaking.Ticket{queue[:3], queue} {
		for _, wait := range []time.Duration{0, time.Minute} {
			if got := chooseMatch(pool, 8, now.Add(wait)); !slices.Equal(got, []*matchmaking.Ticket{a, c}) {
				t.Errorf("after %s with %d tickets: missed the oldest two four-player parties", wait, len(pool))
			}
		}
	}
	if got := chooseMatch([]*matchmaking.Ticket{b, d}, 8, now.Add(time.Minute)); got != nil {
		t.Fatal("bypassed a full-room requirement for the remaining tickets")
	}
}

func TestMatchSelectionReconsidersFiltersAndPartialMinimums(t *testing.T) {
	now := time.Unix(100, 0)
	a := queuedParty("first", 2, 5, now)
	b := queuedParty("strict", 1, 5, now)
	c := queuedParty("third", 2, 5, now)
	d := queuedParty("fourth", 1, 5, now)
	maximum := 5.0
	b.Data.Request.NumericFilters = map[string]matchmaking.NumericRange{"pace": {Max: &maximum}}
	a.Data.Request.NumericProperties = matchmaking.NumericProperties{"pace": 4}
	c.Data.Request.NumericProperties = matchmaking.NumericProperties{"pace": 6}
	d.Data.Request.NumericProperties = matchmaking.NumericProperties{"pace": 7}
	queue := []*matchmaking.Ticket{a, b, c, d}
	if got := chooseMatch(queue, 5, now); !slices.Equal(got, []*matchmaking.Ticket{a, c, d}) {
		t.Fatal("a mutually incompatible earlier party masked a full compatible set")
	}
	a.Data.Request.MinPlayers = 4
	c.Data.Request.MinPlayers = 4
	if got := chooseMatch(queue[:3], 5, now.Add(8*time.Second)); !slices.Equal(got, []*matchmaking.Ticket{a, c}) {
		t.Fatal("a strict minimum on an omitted party prevented a legal partial room")
	}
}

func TestMatchSelectionAtMaximumRoomCapacity(t *testing.T) {
	now := time.Unix(100, 0)
	queue := make([]*matchmaking.Ticket, 64)
	for i := range queue {
		queue[i] = queuedParty("", 1, 64, now)
	}
	if got := chooseMatch(queue, 64, now); !slices.Equal(got, queue) {
		t.Fatal("could not fill all 63 seats beside the anchor")
	}
	stale := queuedParty("old-capacity", 4, 8, now)
	if got := chooseMatch([]*matchmaking.Ticket{stale}, 4, now.Add(time.Minute)); got != nil {
		t.Fatal("a persisted ticket's minimum exceeded the reconfigured capacity")
	}
}

func TestMatchSelectionHonorsStrictestLevelGapAcrossWholeRoom(t *testing.T) {
	now := time.Unix(100, 0)
	a := queuedParty("middle", 1, 3, now)
	b := queuedParty("low", 1, 3, now)
	c := queuedParty("high", 1, 3, now)
	d := queuedParty("same-level", 1, 3, now)
	a.Data.Request.MaxLevelGap = 1
	b.Data.LowLevel, b.Data.HighLevel = 4, 4
	c.Data.LowLevel, c.Data.HighLevel = 6, 6
	if got := chooseMatch([]*matchmaking.Ticket{a, b, c, d}, 3, now); !slices.Equal(got, []*matchmaking.Ticket{a, b, d}) {
		t.Fatal("failed to enforce the middle ticket's gap between the two extremes")
	}
}

func TestConstrainedMatchRetriesAnotherOrderForOldestTicket(t *testing.T) {
	now := time.Unix(100, 0)
	anchor := queuedParty("anchor", 1, 8, now)
	anchor.Data.Request.NumericProperties = matchmaking.NumericProperties{"pace": 0}
	queue := []*matchmaking.Ticket{anchor}
	for i := range 47 {
		// Each of the first 40 candidates accepts the anchor but rejects
		// later parties. The last seven can match one another and the anchor.
		pace := float64(min(i+1, 41))
		ticket := queuedParty("", 1, 8, now)
		ticket.Data.Request.NumericProperties = matchmaking.NumericProperties{"pace": pace}
		ticket.Data.Request.NumericFilters = map[string]matchmaking.NumericRange{"pace": {Max: &pace}}
		queue = append(queue, ticket)
	}
	want := append([]*matchmaking.Ticket{anchor}, queue[41:]...)
	if got := chooseMatch(queue, 8, now.Add(40*time.Second)); !slices.Equal(got, want) {
		t.Fatal("oldest party missed a compatible group beyond the initial search budget")
	}
}

func BenchmarkChooseMatch1024(b *testing.B) {
	now := time.Unix(100, 0)
	for _, name := range []string{"ready", "unfillable_sizes", "incompatible_pairs"} {
		b.Run(name, func(b *testing.B) {
			queue := make([]*matchmaking.Ticket, 1024)
			for i := range queue {
				ticket := queuedParty("", 1, 8, now)
				switch name {
				case "unfillable_sizes":
					ticket.Data.Members = make([]admission.Member, 3)
				case "incompatible_pairs":
					// All A/B pairs are legal, but no three parties can
					// coexist: any two in the same class reject each other.
					key := "a"
					if i%2 == 1 {
						key = "b"
					}
					limit := float64(i + 1)
					ticket.Data.Request.NumericProperties = matchmaking.NumericProperties{"a": 0, "b": 0}
					ticket.Data.Request.NumericProperties[key] = limit
					ticket.Data.Request.NumericFilters = map[string]matchmaking.NumericRange{key: {Max: &limit}}
				}
				queue[i] = ticket
			}
			b.ResetTimer()
			for b.Loop() {
				group := chooseMatch(queue, 8, now.Add(time.Minute))
				if (len(group) == 8) != (name == "ready") {
					b.Fatal("unexpected match")
				}
			}
		})
	}
}

func TestMatchSelectionKeepsRegionAndMutualLevelConditions(t *testing.T) {
	now := time.Now()
	ticket := func(id, region string, level, gap, minPlayers int, wait time.Duration) *matchmaking.Ticket {
		return &matchmaking.Ticket{ID: id, Created: now.Add(-wait), Data: matchmaking.TicketData{
			Request: matchmaking.Request{Region: region, MinPlayers: minPlayers, MaxLevelGap: gap},
			Members: []admission.Member{{Account: id, Character: id}}, LowLevel: level, HighLevel: level,
		}}
	}
	a := ticket("a", "east", 3, 2, 2, time.Second)
	b := ticket("b", "west", 3, 1, 2, time.Second)
	c := ticket("c", "east", 6, 0, 2, time.Second)
	d := ticket("d", "east", 4, 1, 2, time.Second)
	chosen := chooseMatch([]*matchmaking.Ticket{a, b, c, d}, 2, now)
	if len(chosen) != 2 || chosen[0] != a || chosen[1] != d {
		t.Fatalf("wrong matchmaking pair: %v", chosen)
	}
	solo := ticket("solo", "south", 4, 0, 1, 7*time.Second)
	if chosen := chooseMatch([]*matchmaking.Ticket{solo}, 8, now); len(chosen) != 0 {
		t.Fatal("minimum-size match formed before the waiting window")
	}
	if chosen := chooseMatch([]*matchmaking.Ticket{solo}, 8, now.Add(2*time.Second)); len(chosen) != 1 {
		t.Fatal("the allowed minimum-size match did not form after the waiting window")
	}
}

func TestNumericMatchChecksEachSelectedTicket(t *testing.T) {
	now := time.Now()
	max := 5.5
	ticket := func(id string, pace float64, max *float64) *matchmaking.Ticket {
		r := matchmaking.Request{MinPlayers: 3, NumericProperties: map[string]float64{"pace": pace}}
		if max != nil {
			r.NumericFilters = map[string]matchmaking.NumericRange{"pace": {Max: max}}
		}
		return &matchmaking.Ticket{ID: id, Created: now, Data: matchmaking.TicketData{Request: r, Members: []admission.Member{{Account: id}}}}
	}
	a := ticket("a", 4.0, nil)
	b := ticket("b", 4.5, &max)
	c := ticket("c", 6.0, nil)
	d := ticket("d", 5.5, nil)
	group := chooseMatch([]*matchmaking.Ticket{a, b, c, d}, 3, now)
	if len(group) != 3 || group[0] != a || group[1] != b || group[2] != d {
		t.Fatal("the second ticket's range did not filter the third ticket")
	}
	missing := ticket("missing", 0, nil)
	missing.Data.Request.NumericProperties = nil
	if got := chooseMatch([]*matchmaking.Ticket{a, b, missing}, 3, now); got != nil {
		t.Fatal("missing numeric property passed a range")
	}
	duplicate := b.Data.Request
	separate := 5.5
	duplicate.NumericFilters = map[string]matchmaking.NumericRange{"pace": {Max: &separate}}
	if !sameMatchRequest(b.Data.Request, duplicate) {
		t.Fatal("identical numeric ranges did not deduplicate")
	}
	separate = 5.4
	if sameMatchRequest(b.Data.Request, duplicate) {
		t.Fatal("changed numeric ranges deduplicated")
	}
	var wireMatch matchmaking.Request
	if err := json.Unmarshal([]byte(`{"numeric_properties":{"pace":null}}`), &wireMatch); err == nil {
		t.Fatal("a null property became zero")
	}
}
