package backend

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// MatchPolicy is trusted, in-process code outside the simulation tick. Hooks
// must be deterministic, honor cancellation, and leave side effects to the
// platform. Another host can retry a hook whose result was not committed.
type MatchPolicy struct {
	Compare      MatchCompare
	OnGroupReady func(context.Context, MatchBatchView) (MatchRoomPlan, error)
	// Group selects disjoint groups of whole tickets from one mode's queue.
	// A nil selector uses the built-in search.
	Group MatchGroupSelector
	// WaitStages set mode-wide preferences based on each ticket's own age.
	WaitStages []MatchWaitStage
	// ConfirmationTimeout gates automatic placement on a reply from every selected account.
	// Zero starts placement immediately.
	ConfirmationTimeout time.Duration
}

// MatchCompare may add restrictions after the built-in conditions pass. The
// group is valid for the duration of this call.
type MatchCompare func(context.Context, MatchTicketView, MatchGroupView) bool

// MatchGroupSelector returns one slice of ticket IDs per proposed room. The
// platform checks the entire selection before claiming any ticket.
type MatchGroupSelector func(context.Context, MatchCandidateBatch) ([][]string, error)

type MatchCandidateBatch struct {
	Mode      string
	Now       time.Time
	Capacity  int
	MaxGroups int
	Tickets   []MatchCandidate
}

type MatchCandidate struct {
	MatchTicketView
	ExpiresAt   time.Time
	MinPlayers  int
	MaxLevelGap *int // Nil indicates an unrestricted spread.
}

type MatchTicketView struct {
	ID        string
	CreatedAt time.Time
	PartyID   string
	Region    string
	LowLevel  int
	HighLevel int
	data      *matchData
}

func matchTicketView(ticket *matchTicket) MatchTicketView {
	data := &ticket.Data
	return MatchTicketView{ID: ticket.ID, CreatedAt: ticket.Created, PartyID: data.Request.PartyID, Region: data.Request.Region,
		LowLevel: data.LowLevel, HighLevel: data.HighLevel, data: data}
}

func (view MatchTicketView) Players() int { return len(view.data.Members) }

func (view MatchTicketView) Label(key string) (string, bool) {
	value, ok := view.data.Request.Labels[key]
	return value, ok
}

func (view MatchTicketView) StringProperty(key string) (string, bool) {
	value, ok := view.data.Request.StringProperties[key]
	return value, ok
}

func (view MatchTicketView) NumericProperty(key string) (float64, bool) {
	value, ok := view.data.Request.NumericProperties[key]
	return value, ok
}

// Member returns the account and character of the requested ticket slot.
func (view MatchTicketView) Member(slot int) (accountID, characterID string) {
	member := view.data.Members[slot]
	return member.Account, member.Character
}

type MatchGroupView struct{ selected []*searchParty }

func (view MatchGroupView) Len() int { return len(view.selected) }
func (view MatchGroupView) Ticket(index int) MatchTicketView {
	return matchTicketView(view.selected[index].matchTicket)
}

// MatchBatchView retains the same ID and ticket order across retries.
type MatchBatchView struct {
	ID      string
	Mode    string
	Tickets []MatchTicketView
}

// MatchRoomPlan chooses an existing room of the same mode or names a room for
// the platform to allocate. The zero value uses the default hidden room.
type MatchRoomPlan struct {
	RoomID   string `json:"room_id,omitempty"`
	RoomName string `json:"room_name,omitempty"`
}

// ErrMatchGroupRejected requests a terminal result for this ready batch.
// Other errors retry the same batch until the tickets expire or are cancelled.
var ErrMatchGroupRejected = errors.New("matchmaking batch rejected by mode")

var (
	errMatchPolicyBusy  = errors.New("previous match policy call is still running")
	errMatchPolicyPanic = errors.New("match policy panicked")
	errMatchSelection   = errors.New("invalid match group selection")
)

const (
	matchCompareTimeout = 50 * time.Millisecond
	matchGroupTimeout   = 50 * time.Millisecond
	matchReadyTimeout   = 100 * time.Millisecond
)

type matchPolicyError struct {
	mode, stage string
	cause       error
}

func (e *matchPolicyError) Error() string {
	return fmt.Sprintf("match %s hook for %s: %v", e.stage, e.mode, e.cause)
}

func (e *matchPolicyError) Unwrap() error { return e.cause }

func runMatchPolicy[T any](ctx context.Context, matcher *Matchmaker, mode, stage string, budget time.Duration,
	operation func(context.Context) (T, error)) (T, error) {
	var zero T
	if _, busy := matcher.policyRunning.LoadOrStore(mode, struct{}{}); busy {
		return zero, &matchPolicyError{mode, stage, errMatchPolicyBusy}
	}
	work, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	if err := work.Err(); err != nil {
		matcher.policyRunning.Delete(mode)
		return zero, &matchPolicyError{mode, stage, err}
	}
	type result struct {
		value T
		err   error
	}
	done := make(chan result, 1)
	go func() {
		var completed result
		defer func() {
			if recover() != nil {
				completed.err = errMatchPolicyPanic
			}
			matcher.policyRunning.Delete(mode)
			done <- completed
		}()
		completed.value, completed.err = operation(work)
	}()
	select {
	case completed := <-done:
		if err := work.Err(); err != nil {
			return zero, &matchPolicyError{mode, stage, err}
		}
		if completed.err != nil {
			return zero, &matchPolicyError{mode, stage, completed.err}
		}
		return completed.value, nil
	case <-work.Done():
		return zero, &matchPolicyError{mode, stage, work.Err()}
	}
}

func (m *Matchmaker) readyBatch(ctx context.Context, tickets []*matchTicket) error {
	anchor := tickets[0]
	mode := anchor.Data.Request.Mode
	hook := m.rooms.modes[mode].Matchmaking.OnGroupReady
	if hook == nil {
		return m.failPreparation(ctx, tickets, &matchPolicyError{mode, "group-ready", ErrMatchGroupRejected})
	}
	group := MatchBatchView{ID: anchor.Batch, Mode: mode, Tickets: make([]MatchTicketView, 0, len(tickets))}
	for _, ticket := range tickets {
		group.Tickets = append(group.Tickets, matchTicketView(ticket))
	}
	slices.SortFunc(group.Tickets, func(a, b MatchTicketView) int {
		if byTime := a.CreatedAt.Compare(b.CreatedAt); byTime != 0 {
			return byTime
		}
		return strings.Compare(a.ID, b.ID)
	})
	plan, err := runMatchPolicy(ctx, m, mode, "group-ready", matchReadyTimeout, func(work context.Context) (MatchRoomPlan, error) {
		return hook(work, group)
	})
	if err != nil {
		return m.failPreparation(ctx, tickets, err)
	}
	name := strings.TrimSpace(plan.RoomName)
	if plan.RoomID != "" && (!ValidKey(plan.RoomID, 64) || plan.RoomName != "") ||
		plan.RoomName != "" && !validName(name) {
		return m.failPreparation(ctx, tickets, &matchPolicyError{mode, "group-ready", ErrMatchGroupRejected})
	}
	plan.RoomName = name
	return m.coordinate(ctx, 1, func() error { return m.commitMatchPlan(ctx, tickets, plan) })
}

func (m *Matchmaker) failPreparation(ctx context.Context, tickets []*matchTicket, cause error) error {
	err := m.coordinate(ctx, 1, func() error {
		if errors.Is(cause, ErrMatchGroupRejected) || errors.Is(cause, errMatchPolicyPanic) {
			return m.failMatchBatch(ctx, tickets)
		}
		return m.delayMatchBatch(ctx, tickets[0].Batch)
	})
	if err != nil {
		return err
	}
	return cause
}

func (ticket *matchTicket) destinationRoom() string {
	if ticket.Data.RoomPlan != nil {
		return ticket.Data.RoomPlan.RoomID
	}
	return ticket.Data.Request.RoomID
}
