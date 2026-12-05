package game

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/application/jobs"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func (s *Service) deliverRoomProjection(ctx context.Context, room, signal string, payload []byte) error {
	if s.SignalRoom == nil {
		return netcode.ErrSignalUnsupported
	}
	reply, err := s.SignalRoom(ctx, room, signal, payload)
	if errors.Is(err, netcode.ErrSignalRejected) && string(reply) == combat.ProjectionNoSeat ||
		errors.Is(err, netcode.ErrRoomClosed) || errors.Is(err, postgres.ErrNotFound) {
		// Admission reloads committed state after the original seat leaves.
		return nil
	}
	return err
}

func repairRoomProjections[P any](ctx context.Context, rooms []string, attemptTimeout time.Duration,
	pending func(context.Context, []string) ([]P, error),
	apply func(context.Context, P) error, retry func(context.Context, P) error) error {
	if len(rooms) == 0 {
		return nil
	}
	projections, err := pending(ctx, rooms)
	if err != nil {
		return err
	}
	var failures []error
	for _, projection := range projections {
		if ctx.Err() != nil {
			break
		}
		attempt, cancel := context.WithTimeout(ctx, attemptTimeout)
		err := apply(attempt, projection)
		cancel()
		if err != nil {
			failures = append(failures, errors.Join(err, retry(ctx, projection)))
		}
	}
	return errors.Join(failures...)
}

func runRoomProjectionJob(ctx context.Context, localRooms func() []directory.RoomView, logger *slog.Logger,
	domain string, interval time.Duration, repair, prune func(context.Context, []string) error) {
	var nextPrune time.Time
	jobs.Periodic(ctx, interval, 3*time.Second, nil, func(work context.Context) {
		local := localRooms()
		rooms := make([]string, 0, len(local))
		for _, room := range local {
			rooms = append(rooms, room.ID)
		}
		if err := repair(work, rooms); err != nil && work.Err() == nil {
			logger.Warn("Room projection delivery delayed", "domain", domain, "error", err)
		}
		if now := time.Now(); !now.Before(nextPrune) && work.Err() == nil {
			nextPrune = now.Add(time.Minute)
			if err := prune(work, rooms); err != nil && work.Err() == nil {
				logger.Warn("Room projection cleanup delayed", "domain", domain, "error", err)
			}
		}
	})
}
