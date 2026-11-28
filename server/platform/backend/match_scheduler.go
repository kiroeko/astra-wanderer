package backend

import (
	"context"
	"time"
)

const (
	matchSweepInterval = time.Second
	matchSweepBudget   = 5 * time.Second
)

func (m *Matchmaker) canSchedule() bool {
	return m.rooms.node.Role.AllowsMatching() && m.rooms.LeaseActive() && !m.rooms.Draining()
}

func (m *Matchmaker) matchesInline() bool {
	role := m.rooms.node.Role
	return (role == "" || role == NodeCombined) && m.canSchedule()
}

func (m *Matchmaker) requestSweep() {
	if !m.rooms.node.Role.AllowsMatching() {
		return
	}
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// RunMatchmaking follows the shared queue independently of room maintenance.
// The PostgreSQL gate makes each sweep exclusive across all scheduling nodes.
func (a *API) RunMatchmaking(ctx context.Context) {
	m := &a.matcher
	if !m.rooms.node.Role.AllowsMatching() || !m.started.CompareAndSwap(false, true) {
		return
	}
	defer m.started.Store(false)

	ticker := time.NewTicker(matchSweepInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		sweep, cancel := context.WithTimeout(ctx, matchSweepBudget)
		err := m.Tick(sweep)
		cancel()
		if err != nil && ctx.Err() == nil {
			a.logger.Warn("Matchmaking delayed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-m.wake:
		}
	}
}
