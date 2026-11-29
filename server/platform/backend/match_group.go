package backend

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func (m *Matchmaker) selectMatchBatch(ctx context.Context, mode ModeView, now time.Time, limit int, policy MatchPolicy) (int, error) {
	tickets, err := m.queue().Candidates(ctx, mode.Key, "")
	if err != nil || len(tickets) == 0 {
		return 0, err
	}
	position, err := m.queue().Position(ctx, mode.Key)
	if err != nil {
		return 0, err
	}
	start := 0
	if position != nil {
		start = position.Index(tickets)
	}
	groups, err := runMatchPolicy(ctx, m, mode.Key, "group", matchGroupTimeout, func(work context.Context) ([][]*matchmaking.Ticket, error) {
		return selectMatchGroups(work, mode, now, limit, policy, tickets, start)
	})
	if err != nil || !m.canSchedule() {
		return 0, err
	}
	var resume *matchmaking.QueuePosition
	if len(tickets) > 1 {
		next := tickets[(start+1)%len(tickets)]
		resume = &matchmaking.QueuePosition{Created: next.Created, ID: next.ID}
	}
	if len(groups) == 0 {
		if position != nil || resume != nil {
			return 0, m.queue().SavePosition(ctx, mode.Key, resume)
		}
		return 0, nil
	}
	claimed, err := m.claimMatchGroups(ctx, groups, policy, resume)
	if err != nil || !claimed {
		return 0, err
	}
	if policy.ConfirmationTimeout == 0 {
		for _, group := range groups {
			err = errors.Join(err, m.assign(ctx, group, mode.Capacity))
		}
	}
	return len(groups), err
}

func selectMatchGroups(ctx context.Context, mode ModeView, now time.Time, limit int, policy MatchPolicy,
	tickets []*matchmaking.Ticket, start int) ([][]*matchmaking.Ticket, error) {
	input := MatchCandidateBatch{Mode: mode.Key, Now: now, Capacity: mode.Capacity, MaxGroups: limit,
		Tickets: make([]MatchCandidate, 0, len(tickets))}
	byID := make(map[string]*matchmaking.Ticket, len(tickets))
	for offset := range tickets {
		ticket := tickets[(start+offset)%len(tickets)]
		players, gap := matchWaitRequirements(ticket, mode.Capacity, now.Sub(ticket.Created), policy.WaitStages)
		candidate := MatchCandidate{MatchTicketView: matchTicketView(ticket), ExpiresAt: ticket.Expires, MinPlayers: players}
		if gap != unrestrictedMatchGap {
			candidate.MaxLevelGap = &gap
		}
		input.Tickets = append(input.Tickets, candidate)
		byID[ticket.ID] = ticket
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result, err := policy.Group(ctx, input)
	if err != nil {
		return nil, err
	}
	if len(result) > limit {
		return nil, errMatchSelection
	}
	groups := make([][]*matchmaking.Ticket, 0, len(result))
	for _, selected := range result {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(selected) == 0 || len(selected) > mode.Capacity {
			return nil, errMatchSelection
		}
		group := make([]*matchmaking.Ticket, 0, len(selected))
		for _, id := range selected {
			ticket, ok := byID[id]
			if !ok {
				return nil, errMatchSelection
			}
			delete(byID, id) // A ticket can appear only once, across the whole result.
			group = append(group, ticket)
		}
		slices.SortFunc(group, func(a, b *matchmaking.Ticket) int {
			if byTime := a.Created.Compare(b.Created); byTime != 0 {
				return byTime
			}
			return strings.Compare(a.ID, b.ID)
		})
		if !validSelectedMatchGroup(ctx, mode.Capacity, now, policy, group) {
			return nil, errMatchSelection
		}
		groups = append(groups, group)
	}
	return groups, ctx.Err()
}

func validSelectedMatchGroup(ctx context.Context, capacity int, now time.Time, policy MatchPolicy, group []*matchmaking.Ticket) bool {
	anchor := group[0].Data.Request
	selected := make([]*searchParty, 0, len(group))
	levels := matchLevels{low: group[0].Data.LowLevel, high: group[0].Data.HighLevel, gap: unrestrictedMatchGap}
	seats, required := 0, 0
	for _, ticket := range group {
		data := &ticket.Data
		if ctx.Err() != nil || data.Request.Region != anchor.Region || !maps.Equal(data.Request.Labels, anchor.Labels) ||
			data.Request.RoomID != "" || len(data.Members) == 0 || !now.Before(ticket.Expires) {
			return false
		}
		seats += len(data.Members)
		if seats > capacity {
			return false
		}
		players, gap := matchWaitRequirements(ticket, capacity, now.Sub(ticket.Created), policy.WaitStages)
		required = max(required, players)
		var fits bool
		if levels, fits = levels.add(data, gap); !fits {
			return false
		}
		party := &searchParty{Ticket: ticket}
		party.indexFilters(nil, nil)
		if !compatibleGroup(selected, party) {
			return false
		}
		selected = append(selected, party)
	}
	if seats < required {
		return false
	}
	if policy.Compare != nil {
		for i := 1; i < len(selected); i++ {
			if ctx.Err() != nil || !policy.Compare(ctx, matchTicketView(group[i]), MatchGroupView{selected[:i]}) {
				return false
			}
		}
	}
	return true
}
