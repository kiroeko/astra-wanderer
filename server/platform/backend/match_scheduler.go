package backend

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

const (
	matchSweepInterval = time.Second
	matchSweepBudget   = 5 * time.Second
	matchModeWorkers   = 4
	matchModeBurst     = 4
)

func (m *Matchmaker) canSchedule() bool {
	return m.rooms.node.Role.AllowsMatching() && m.rooms.LeaseActive() && !m.rooms.Draining()
}

func (m *Matchmaker) matchesInline() bool {
	role := m.rooms.node.Role
	return (role == "" || role == roomdirectory.NodeCombined) && m.canSchedule()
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

func (m *Matchmaker) withModeSweep(ctx context.Context, mode string, work func() error) error {
	active := m.modeWorkers.Add(1)
	defer m.modeWorkers.Add(-1)
	if active > matchModeWorkers || !m.canSchedule() {
		return nil
	}
	return m.queue().Gate(ctx, matchmaking.ModeGate(mode), 0, func() error {
		if !m.canSchedule() {
			return nil
		}
		return work()
	})
}

func (m *Matchmaker) admissionOpen(ctx context.Context, mode string) (bool, error) {
	err := admission.Check(ctx, m.db, mode)
	if errors.Is(err, admission.ErrPaused) {
		return false, nil
	}
	return err == nil, err
}

func (m *Matchmaker) inlineMatch(ctx context.Context, mode Mode, batch string, now time.Time) error {
	return m.withModeSweep(ctx, mode.Key, func() error {
		if open, err := m.admissionOpen(ctx, mode.Key); !open {
			return err
		}
		capacity := mode.Options.Config.MaxPlayers
		if batch != "" {
			return m.placeMatchBatch(ctx, mode.Key, batch, capacity)
		}
		if mode.Matchmaking.Group != nil {
			return nil // Whole-queue selection runs on the scheduler's group budget.
		}
		_, err := m.fill(ctx, mode.Key, capacity, now)
		return err
	})
}

func (m *Matchmaker) tickMode(ctx context.Context, mode ModeView, burst int) error {
	return m.withModeSweep(ctx, mode.Key, func() error {
		if err := m.coordinate(ctx, 0, func() error { return m.queue().PrunePlacements(ctx, mode.Key) }); err != nil {
			return err
		}
		if !m.rooms.modes[mode.Key].activityOpenAt(time.Now()) {
			return m.coordinate(ctx, 0, func() error { return m.queue().CancelPendingMode(ctx, mode.Key) })
		}
		if open, err := m.admissionOpen(ctx, mode.Key); !open {
			return err
		}
		batches, err := m.queue().DueBatches(ctx, mode.Key, burst)
		if err != nil {
			return err
		}
		var outcome error
		remaining := burst
		active := func() bool { return ctx.Err() == nil && m.canSchedule() }
		resume := func(limit int) {
			for range min(limit, len(batches)) {
				if !active() {
					return
				}
				outcome = errors.Join(outcome, m.placeMatchBatch(ctx, mode.Key, batches[0], mode.Capacity))
				batches = batches[1:]
				remaining--
			}
		}
		// Give confirmed groups and fresh searches each a share of the
		// burst. Unused fresh slots go back to the original due batch list.
		resume((burst + 1) / 2)
		if remaining == 0 || !active() {
			return errors.Join(outcome, ctx.Err())
		}
		var now time.Time
		if err := m.db.QueryRowContext(ctx, `SELECT statement_timestamp()`).Scan(&now); err != nil {
			return errors.Join(outcome, err)
		}
		if policy := m.rooms.modes[mode.Key].Matchmaking; policy.Group != nil {
			formed, err := m.selectMatchBatch(ctx, mode, now, remaining, policy)
			remaining -= formed
			outcome = errors.Join(outcome, err)
		} else {
			for remaining > 0 && active() {
				formed, err := m.fill(ctx, mode.Key, mode.Capacity, now)
				if formed {
					remaining--
				}
				outcome = errors.Join(outcome, err)
				if err != nil || !formed {
					break
				}
			}
		}
		resume(remaining)
		return errors.Join(outcome, ctx.Err())
	})
}

func (m *Matchmaker) maintainQueue(ctx context.Context) error {
	if err := m.coordinate(ctx, 0, func() error { return m.queue().Prune(ctx) }); err != nil {
		return err
	}
	modes, err := m.queue().ExpiredPlacementModes(ctx)
	if err != nil {
		return err
	}
	var delayed error
	for _, mode := range modes {
		if _, configured := m.rooms.modes[mode]; configured {
			continue // The active mode loop already owns its placement cleanup.
		}
		delayed = errors.Join(delayed, m.withModeSweep(ctx, mode, func() error {
			return m.coordinate(ctx, 0, func() error { return m.queue().PrunePlacements(ctx, mode) })
		}))
	}
	return delayed
}

func (m *Matchmaker) orderedSweepModes() []ModeView {
	modes := m.rooms.Modes()
	if len(modes) > 1 {
		first := int((m.modeCursor.Add(1) - 1) % uint64(len(modes)))
		modes = append(modes[first:len(modes):len(modes)], modes[:first]...)
	}
	return modes
}

func (m *Matchmaker) Tick(ctx context.Context) error {
	if !m.canSchedule() {
		return nil
	}
	result := m.maintainQueue(ctx)
	modes := m.orderedSweepModes()
	lanes := make(chan ModeView, len(modes))
	for _, mode := range modes {
		lanes <- mode
	}
	close(lanes)
	outcomes := make(chan error, len(modes))
	var workers sync.WaitGroup
	for range min(matchModeWorkers, len(modes)) {
		workers.Go(func() {
			for mode := range lanes {
				if ctx.Err() != nil {
					break
				}
				outcomes <- m.tickMode(ctx, mode, 2)
			}
		})
	}
	workers.Wait()
	close(outcomes)
	for outcome := range outcomes {
		result = errors.Join(result, outcome)
	}
	return errors.Join(result, ctx.Err())
}

// Run schedules modes independently of room maintenance and one
// another. A pending placement only occupies its own mode and one work slot.
func (m *Matchmaker) Run(ctx context.Context) {
	if !m.rooms.node.Role.AllowsMatching() || !m.started.CompareAndSwap(false, true) {
		return
	}
	defer m.started.Store(false)

	ticker := time.NewTicker(matchSweepInterval)
	defer ticker.Stop()
	var workers sync.WaitGroup
	defer workers.Wait()
	running := make(map[string]struct{})
	completed := make(chan string, matchModeWorkers+1)
	const maintenance = "" // Registered mode keys are nonempty.
	start := func(key string, work func(context.Context) error) {
		running[key] = struct{}{}
		workers.Go(func() {
			sweep, cancel := context.WithTimeout(ctx, matchSweepBudget)
			defer cancel()
			if err := work(sweep); err != nil && ctx.Err() == nil {
				m.logger.Warn("Matchmaking delayed", "mode", key, "error", err)
			}
			completed <- key
		})
	}
	for ctx.Err() == nil {
		if m.canSchedule() {
			if _, exists := running[maintenance]; !exists {
				start(maintenance, m.maintainQueue)
			}
			for _, mode := range m.orderedSweepModes() {
				if len(running) >= matchModeWorkers+1 {
					break
				}
				if _, exists := running[mode.Key]; !exists {
					start(mode.Key, func(sweep context.Context) error { return m.tickMode(sweep, mode, matchModeBurst) })
				}
			}
		}
		// A completion frees a slot without spinning through an empty queue.
	wait:
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				break wait
			case <-m.wake:
				break wait
			case key := <-completed:
				delete(running, key)
			}
		}
	}
}
