package backend

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"time"

	"github.com/go-sql-driver/mysql"
)

const DefaultRewardCommitTimeout = 2 * time.Second

// RewardQueue commits room effects before publication and wakes a worker to
// settle durable room rewards. All nodes can settle the same MySQL outbox.
type RewardQueue struct {
	store   *Store
	timeout time.Duration
	wake    chan struct{}
}

func NewRewardQueue(store *Store, timeout time.Duration) *RewardQueue {
	return &RewardQueue{store: store, timeout: timeout, wake: make(chan struct{}, 1)}
}

func (q *RewardQueue) Submit(ctx context.Context, result RoomReward) error {
	if err := CommitIdempotent(ctx, q.timeout, func(ctx context.Context) error { return q.store.stageRoomReward(ctx, result) }); err != nil {
		return err
	}
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return nil
}

// CommitIdempotent retries the same write once after a transient or ambiguous MySQL failure.
func CommitIdempotent(ctx context.Context, timeout time.Duration, write func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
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
	return q.store.settlePendingRewards(ctx)
}
