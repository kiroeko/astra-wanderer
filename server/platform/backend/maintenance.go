package backend

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

const (
	maintenanceInterval = 2 * time.Second
	maintenanceBudget   = time.Second
)

// ErrHostLeaseExpired signals that this host must stop accepting room traffic.
var ErrHostLeaseExpired = errors.New("cluster node lease expired")

// RunHostLease renews this host's authority independently of ordinary
// maintenance and tells the supervisor when that authority has expired.
func (a *API) RunHostLease(ctx context.Context) error {
	directory := a.rooms.directory
	if directory == nil {
		<-ctx.Done()
		return nil
	}

	ticker := time.NewTicker(maintenanceInterval)
	defer ticker.Stop()
	expiry := time.NewTimer(time.Until(*directory.deadline.Load()))
	defer expiry.Stop()

	for ctx.Err() == nil {
		if !directory.active() {
			return ErrHostLeaseExpired
		}
		select {
		case <-ctx.Done():
			return nil
		case <-expiry.C:
			return ErrHostLeaseExpired
		case <-ticker.C:
			deadline := time.Now().Add(maintenanceBudget)
			if lease := *directory.deadline.Load(); lease.Before(deadline) {
				deadline = lease
			}
			work, cancel := context.WithDeadline(ctx, deadline)
			err := directory.renew(work)
			cancel()
			if err != nil && ctx.Err() == nil {
				a.logger.Error("Room host lease renewal failed", "error", err)
			}
			expiry.Reset(time.Until(*directory.deadline.Load()))
		}
	}
	return nil
}

type maintenanceJob struct {
	failure string
	run     func(context.Context) error
	level   slog.Level
	wake    <-chan struct{}
}

// RunMaintenance runs one worker per maintenance job. Slow queries, room
// locks, and reward wakes affect their own worker. The caller owns host lease
// renewal separately and must cancel and join this worker before closing the
// store or attempting a final drain.
func (a *API) RunMaintenance(ctx context.Context) {
	jobs := []maintenanceJob{
		{failure: "Room cleanup delayed", run: a.rooms.Reap, level: slog.LevelError},
		{failure: "Room directory update delayed", run: a.rooms.refreshDirectory, level: slog.LevelError},
		{failure: "Room chat member update delayed", run: a.rooms.refreshRoomChatPresence, level: slog.LevelError},
		{failure: "Saved world update delayed", run: a.rooms.refreshWorlds, level: slog.LevelError},
		{failure: "Tournament settlement delayed", run: a.store.settleTournaments, level: slog.LevelError},
		{failure: "Party application cleanup delayed", run: a.store.prunePartyApplications, level: slog.LevelWarn},
		{failure: "Party data cleanup delayed", run: a.store.prunePartyData, level: slog.LevelWarn},
	}
	if directory := a.rooms.directory; directory != nil {
		jobs = append(jobs, maintenanceJob{failure: "Portal handoff cleanup delayed", run: directory.seats().PrunePassages, level: slog.LevelWarn})
	}
	if a.rewards != nil {
		jobs = append(jobs, maintenanceJob{failure: "Reward settlement delayed", run: a.FlushRewards, level: slog.LevelError, wake: a.rewards.wake})
	}
	if a.rooms.capturesRecoveryCheckpoints() {
		jobs = append(jobs,
			maintenanceJob{failure: "Room checkpoint capture delayed", run: a.rooms.captureRecoveryCheckpoints, level: slog.LevelWarn},
			maintenanceJob{failure: "Room recovery delayed", run: a.rooms.restoreExpiredRooms, level: slog.LevelWarn})
	}

	var workers sync.WaitGroup
	for _, config := range a.platforms {
		if config.Report.Provider != nil || config.RefundRequester != nil || config.AgreementProvider != nil {
			workers.Go(func() { a.runPlatformMaintenance(ctx, config) })
		}
	}
	for _, job := range jobs {
		workers.Go(func() {
			runMaintenanceJob(ctx, job.wake, func(work context.Context) {
				if err := job.run(work); err != nil && ctx.Err() == nil {
					a.logger.Log(ctx, job.level, job.failure, "error", err)
				}
			})
		})
	}
	workers.Wait()
}

func runMaintenanceJob(ctx context.Context, wake <-chan struct{}, run func(context.Context)) {
	ticker := time.NewTicker(maintenanceInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-wake:
		}
		if ctx.Err() != nil {
			return
		}
		work, cancel := context.WithTimeout(ctx, maintenanceBudget)
		run(work)
		cancel()
	}
}

// FlushRewards drains available durable rewards. Callers performing final
// shutdown wait for RunMaintenance to exit before making this final attempt.
func (a *API) FlushRewards(ctx context.Context) error {
	if a.rewards == nil {
		return nil
	}
	return a.rewards.Flush(ctx)
}
