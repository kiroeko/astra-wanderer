package backend

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func TestMatchGroupValidatesEveryReturnedTicket(t *testing.T) {
	now := time.Now()
	mode := ModeView{Key: "battle", Capacity: 2}
	for _, fixture := range []struct {
		name   string
		groups [][]string
		change func(*matchmaking.Ticket)
	}{
		{name: "unknown", groups: [][]string{{"a", "b"}, {"c", "foreign"}}},
		{name: "overlapping", groups: [][]string{{"a", "b"}, {"b", "c"}}},
		{name: "empty", groups: [][]string{{"a", "b"}, {}}},
		{name: "too many groups", groups: [][]string{{"a", "b"}, {"c", "d"}, {"e", "f"}}},
		{name: "minimum", groups: [][]string{{"a", "b"}, {"d"}}},
		{name: "whole party capacity", change: func(ticket *matchmaking.Ticket) { ticket.Data.Members = make([]admission.Member, 2) }},
		{name: "region", change: func(ticket *matchmaking.Ticket) { ticket.Data.Request.Region = "west" }},
		{name: "labels", change: func(ticket *matchmaking.Ticket) { ticket.Data.Request.Labels = map[string]string{"build": "1"} }},
		{name: "level gap", change: func(ticket *matchmaking.Ticket) {
			ticket.Data.LowLevel, ticket.Data.HighLevel, ticket.Data.Request.MaxLevelGap = 3, 3, 1
		}},
		{name: "numeric filter", change: func(ticket *matchmaking.Ticket) {
			ticket.Data.Request.NumericFilters = map[string]matchmaking.NumericRange{"rating": {Min: new(1.0)}}
		}},
		{name: "string filter", change: func(ticket *matchmaking.Ticket) {
			ticket.Data.Request.StringFilters = map[string][]string{"locale": {"zh"}}
		}},
		{name: "expired", change: func(ticket *matchmaking.Ticket) { ticket.Expires = now }},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			tickets := make([]*matchmaking.Ticket, 0, 6)
			for index, id := range []string{"a", "b", "c", "d", "e", "f"} {
				ticket := queuedParty(id, 1, 2, now.Add(-time.Duration(6-index)*time.Second))
				ticket.Expires = now.Add(time.Minute)
				tickets = append(tickets, ticket)
			}
			if fixture.change != nil {
				fixture.change(tickets[3])
			}
			groups := fixture.groups
			if groups == nil {
				groups = [][]string{{"a", "b"}, {"c", "d"}}
			}
			policy := MatchPolicy{Group: func(context.Context, MatchCandidateBatch) ([][]string, error) { return groups, nil }}
			result, err := selectMatchGroups(t.Context(), mode, now, 2, policy, tickets, 0)
			if result != nil || !errors.Is(err, errMatchSelection) {
				t.Fatalf("invalid selection yielded %v, %v", result, err)
			}
		})
	}
}

func TestMatchGroupComposesWithWaitRequirementsAndCompare(t *testing.T) {
	now := time.Now()
	mode := ModeView{Key: "battle", Capacity: 3}
	old := queuedParty("a", 1, 2, now.Add(-12*time.Second))
	peer := queuedParty("b", 1, 2, now.Add(-10*time.Second))
	young := queuedParty("c", 1, 2, now.Add(-time.Second))
	tickets := []*matchmaking.Ticket{old, peer, young}
	for _, ticket := range tickets {
		ticket.Expires = now.Add(time.Minute)
	}
	requested := [][]string{{"b", "a"}}
	allow := true
	policy := MatchPolicy{
		WaitStages: []MatchWaitStage{{PreferredPlayers: 3, MaxLevelGap: new(0)}, {AfterSeconds: 8, PreferredPlayers: 2}},
		Group: func(_ context.Context, input MatchCandidateBatch) ([][]string, error) {
			first, second, third := input.Tickets[0], input.Tickets[1], input.Tickets[2]
			if input.Mode != mode.Key || input.Now != now || input.Capacity != 3 || input.MaxGroups != 1 ||
				first.ID != "c" || first.MinPlayers != 3 || first.MaxLevelGap == nil || *first.MaxLevelGap != 0 ||
				second.ID != "a" || second.MinPlayers != 2 || second.MaxLevelGap != nil ||
				third.ID != "b" || third.MinPlayers != 2 || third.ExpiresAt != peer.Expires {
				t.Fatalf("unexpected selection context: %+v", input)
			}
			return requested, nil
		},
		Compare: func(_ context.Context, ticket MatchTicketView, group MatchGroupView) bool {
			if group.Len() != 1 || group.Ticket(0).ID != "a" || ticket.ID != "b" {
				t.Fatal("comparison did not use canonical age order")
			}
			return allow
		},
	}
	result, err := selectMatchGroups(t.Context(), mode, now, 1, policy, tickets, 2)
	if err != nil || len(result) != 1 || !slices.Equal(result[0], []*matchmaking.Ticket{old, peer}) {
		t.Fatalf("valid selection yielded %v, %v", result, err)
	}
	allow = false
	if result, err := selectMatchGroups(t.Context(), mode, now, 1, policy, tickets, 2); result != nil || !errors.Is(err, errMatchSelection) {
		t.Fatalf("comparison rejected selection, got %v, %v", result, err)
	}
	requested = [][]string{{"a", "c"}}
	if result, err := selectMatchGroups(t.Context(), mode, now, 1, policy, tickets, 2); result != nil || !errors.Is(err, errMatchSelection) {
		t.Fatalf("young ticket cannot relax yet, got %v, %v", result, err)
	}
}
