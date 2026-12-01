package backend

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/application/jobs"
)

const (
	maintenanceInterval = 2 * time.Second
	maintenanceBudget   = time.Second
)

// ErrHostLeaseExpired signals that this host must stop accepting room traffic.
var ErrHostLeaseExpired = errors.New("cluster node lease expired")

// RunHostLease renews this host's authority independently of ordinary
// maintenance and tells the supervisor when that authority has expired.
func (r *Rooms) RunHostLease(ctx context.Context, logger *slog.Logger) error {
	directory := r.directory
	if directory == nil {
		<-ctx.Done()
		return nil
	}
	deadline := directory.deadline.Load()
	if deadline == nil {
		return ErrHostLeaseExpired
	}

	ticker := time.NewTicker(maintenanceInterval)
	defer ticker.Stop()
	expiry := time.NewTimer(time.Until(*deadline))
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
				logger.Error("Room host lease renewal failed", "error", err)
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

// RunMaintenance runs one worker for each installed room maintenance task.
// Slow queries and room locks affect their own worker. Host lease renewal runs
// separately. Join this worker before closing the store or draining rooms.
func (r *Rooms) RunMaintenance(ctx context.Context, logger *slog.Logger) {
	jobs := []maintenanceJob{
		{failure: "Room cleanup delayed", run: r.Reap, level: slog.LevelError},
	}
	if r.watchesVisitorOwnerPresence() {
		jobs = append(jobs, maintenanceJob{failure: "Ending visits after owner logout delayed", run: r.endVisitsWithOfflineOwners, level: slog.LevelWarn})
	}
	if r.store != nil {
		var temporaryModes []string
		for _, mode := range r.modes {
			if mode.TemporaryPersonalWorld {
				temporaryModes = append(temporaryModes, mode.Key)
			}
		}
		if len(temporaryModes) != 0 {
			jobs = append(jobs, maintenanceJob{failure: "Saved world retirement delayed", level: slog.LevelWarn,
				run: func(ctx context.Context) error { return r.reapRetiredWorlds(ctx, temporaryModes) }})
		}
	}
	if directory := r.directory; directory != nil {
		jobs = append(jobs,
			maintenanceJob{failure: "Room directory update delayed", run: r.refreshDirectory, level: slog.LevelError},
			maintenanceJob{failure: "Portal handoff cleanup delayed", run: directory.seats().PrunePassages, level: slog.LevelWarn})
	}
	if r.capturesRecoveryCheckpoints() {
		jobs = append(jobs,
			maintenanceJob{failure: "Room checkpoint capture delayed", run: r.captureRecoveryCheckpoints, level: slog.LevelWarn},
			maintenanceJob{failure: "Room recovery delayed", run: r.restoreExpiredRooms, level: slog.LevelWarn})
	}

	var workers sync.WaitGroup
	for _, job := range jobs {
		workers.Go(func() { job.serve(ctx, logger) })
	}
	workers.Wait()
}

func (job maintenanceJob) serve(ctx context.Context, logger *slog.Logger) {
	runMaintenanceJob(ctx, job.wake, func(work context.Context) {
		if err := job.run(work); err != nil && ctx.Err() == nil {
			logger.Log(ctx, job.level, job.failure, "error", err)
		}
	})
}

func (a *API) RunTournamentSettlements(ctx context.Context) {
	a.store.tournamentSettlement.Run(ctx, a.logger)
}

func (a *API) RunRoomChatProjection(ctx context.Context) {
	job := maintenanceJob{failure: "Room chat member update delayed", run: a.rooms.refreshRoomChatPresence, level: slog.LevelError}
	job.serve(ctx, a.logger)
}

func (a *API) RunWorldProjection(ctx context.Context) {
	job := maintenanceJob{failure: "Saved world update delayed", run: a.rooms.refreshWorlds, level: slog.LevelError}
	job.serve(ctx, a.logger)
}

func (a *API) RunPartyMaintenance(ctx context.Context) {
	var workers sync.WaitGroup
	for _, job := range []maintenanceJob{
		{failure: "Party application cleanup delayed", run: a.store.prunePartyApplications, level: slog.LevelWarn},
		{failure: "Party data cleanup delayed", run: a.store.prunePartyData, level: slog.LevelWarn},
	} {
		workers.Go(func() { job.serve(ctx, a.logger) })
	}
	workers.Wait()
}

func (a *API) RunRewardDelivery(ctx context.Context) {
	if a.rewards != nil {
		a.rewards.Run(ctx, a.logger)
	}
}

func (q *RewardQueue) Run(ctx context.Context, logger *slog.Logger) {
	job := maintenanceJob{failure: "Reward settlement delayed", run: q.Flush, level: slog.LevelError, wake: q.wake}
	job.serve(ctx, logger)
}

func (a *API) RunCommerceMaintenance(ctx context.Context) {
	var workers sync.WaitGroup
	for _, config := range a.platforms {
		if config.Report.Provider != nil || config.RefundRequester != nil || config.AgreementProvider != nil {
			workers.Go(func() { a.runPlatformMaintenance(ctx, config) })
		}
	}
	workers.Wait()
}

func runMaintenanceJob(ctx context.Context, wake <-chan struct{}, run func(context.Context)) {
	jobs.Periodic(ctx, maintenanceInterval, maintenanceBudget, wake, run)
}

// FlushRewards drains available durable rewards. Callers performing final
// shutdown wait for RunRewardDelivery to exit before making this final attempt.
func (a *API) FlushRewards(ctx context.Context) error {
	if a.rewards == nil {
		return nil
	}
	return a.rewards.Flush(ctx)
}
