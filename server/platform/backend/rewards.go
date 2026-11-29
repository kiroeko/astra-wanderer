package backend

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const DefaultRewardCommitTimeout = 2 * time.Second

// RewardQueue commits room effects before publication and wakes a worker to
// settle durable room rewards. All nodes can settle the same PostgreSQL outbox.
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
	q.signal()
	return nil
}

// SubmitRoomResult registers the immutable result and its exact authority image
// together when recovery is configured for this room.
func (q *RewardQueue) SubmitRoomResult(ctx context.Context, result RoomReward, batch netcode.RoomEvents) error {
	boundary, err := batch.ResultCheckpoint()
	if err != nil {
		return err
	}
	if boundary.Authority == "" {
		return q.Submit(ctx, result)
	}
	image, err := checkRoomCheckpoint(boundary.Data)
	if err != nil || len(boundary.Authority) != 26 || !ValidKey(boundary.Authority, 26) ||
		image.Room != result.Room || image.Epoch != result.Epoch || uint64(image.Tick) != result.Tick {
		return ErrInvalid
	}
	checkpoint := &roomRewardCheckpoint{image: image, incarnation: boundary.Authority}
	if err := CommitIdempotent(ctx, q.timeout, func(ctx context.Context) error {
		return q.store.stageRoomRewardWithCheckpoint(ctx, result, checkpoint)
	}); err != nil {
		return err
	}
	q.signal()
	return nil
}

func (q *RewardQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// CommitIdempotent retries the same write once after a transient or ambiguous PostgreSQL failure.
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
	switch SQLState(err) {
	case "40001", "40P01", "55P03": // Serialization failure, deadlock, or lock timeout.
		return true
	}
	var networkError net.Error
	return errors.Is(err, driver.ErrBadConn) || errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &networkError)
}

func (q *RewardQueue) Flush(ctx context.Context) error {
	return q.store.settlePendingRewards(ctx)
}
