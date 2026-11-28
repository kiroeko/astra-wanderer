package backend

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/kiroeko/astra-wanderer/server/netcode"
)

const DefaultRewardCommitTimeout = 2 * time.Second

// RewardQueue commits room effects before publication and wakes a worker to
// settle durable victory intents. All nodes can settle the same MySQL outbox.
type RewardQueue struct {
	store   *Store
	timeout time.Duration
	wake    chan struct{}
}

func NewRewardQueue(store *Store, timeout time.Duration) *RewardQueue {
	return &RewardQueue{store: store, timeout: timeout, wake: make(chan struct{}, 1)}
}

func (q *RewardQueue) OnDefeat(mode string, eventKind uint32, target netcode.ActorID, gold int64, item ItemStack) func(context.Context, netcode.RoomEvents) error {
	return func(ctx context.Context, batch netcode.RoomEvents) error {
		for _, event := range batch.Events {
			if event.Kind != eventKind || event.Target != target || event.Source == target {
				continue
			}
			// Arena has one victory per room/epoch/tick. Repeated defeat events
			// in the same tick share the result and its full participant set.
			result := Victory{Room: batch.Room, Epoch: batch.Epoch, Tick: uint64(batch.Tick), Mode: mode, Gold: gold, Item: item,
				OccurredAt: batch.OccurredAt}
			for _, member := range batch.Members {
				if member.Actor != 0 {
					result.Characters = append(result.Characters, member.Principal)
				}
			}
			if len(result.Characters) == 0 {
				return nil
			}
			if err := q.commit(ctx, func(ctx context.Context) error { return q.store.stageVictory(ctx, result) }); err != nil {
				return err
			}
			select {
			case q.wake <- struct{}{}:
			default:
			}
			return nil
		}
		return nil
	}
}

func (q *RewardQueue) commit(ctx context.Context, write func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, q.timeout)
	defer cancel()
	err := write(ctx)
	if ctx.Err() != nil || !retryableRewardWrite(err) {
		return err
	}
	// A lost connection may hide a successful COMMIT. Retry the identical
	// intent once, with its original time and idempotency key.
	return write(ctx)
}

func retryableRewardWrite(err error) bool {
	var serverError *mysql.MySQLError
	var networkError net.Error
	return errors.Is(err, driver.ErrBadConn) || errors.Is(err, mysql.ErrInvalidConn) || errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &networkError) ||
		(errors.As(err, &serverError) && (serverError.Number == 1205 || serverError.Number == 1213))
}

func (q *RewardQueue) Flush(ctx context.Context) error {
	return q.store.settlePendingVictories(ctx)
}
