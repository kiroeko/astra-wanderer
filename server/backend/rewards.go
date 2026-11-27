package backend

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	netcode "github.com/kiroeko/astra-wanderer/server"
)

// RewardQueue transfers trusted victory intents out of the tick loop. The
// MySQL outbox retains staged jobs until the payout transaction commits.
type RewardQueue struct {
	jobs     chan rewardWork
	wake     chan struct{}
	unstaged atomic.Int64
	mu       sync.Mutex
	current  *rewardWork
}

type rewardWork struct {
	victory *Victory
	drops   []pendingDrop
}

func NewRewardQueue() *RewardQueue {
	return &RewardQueue{jobs: make(chan rewardWork, 256), wake: make(chan struct{}, 1)}
}

func (q *RewardQueue) OnDefeat(mode string, eventKind uint32, target netcode.ActorID, gold int64, item ItemStack) func(netcode.RoomEvents) error {
	return func(batch netcode.RoomEvents) error {
		for _, event := range batch.Events {
			if event.Kind != eventKind || event.Target != target || event.Source == target {
				continue
			}
			result := Victory{Room: batch.Room, Epoch: batch.Epoch, Tick: uint64(batch.Tick), Mode: mode, Gold: gold, Item: item,
				OccurredAt: time.Now().UTC()}
			for _, member := range batch.Members {
				if member.Actor != 0 {
					result.Characters = append(result.Characters, member.Principal)
				}
			}
			if len(result.Characters) == 0 {
				return nil
			}
			return q.enqueue(rewardWork{victory: &result})
		}
		return nil
	}
}

func (q *RewardQueue) enqueue(work rewardWork) error {
	q.unstaged.Add(1)
	select {
	case q.jobs <- work:
		select {
		case q.wake <- struct{}{}:
		default:
		}
		return nil
	default:
		q.unstaged.Add(-1)
		return errors.New("battle settlement queue is full")
	}
}

func (q *RewardQueue) Flush(ctx context.Context, store *Store) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	return errors.Join(q.stage(ctx, store), store.settlePendingVictories(ctx))
}

func (q *RewardQueue) stage(ctx context.Context, store *Store) error {
	var invalid []error
	for ctx.Err() == nil {
		if q.current == nil {
			select {
			case job := <-q.jobs:
				q.current = &job
			default:
				return errors.Join(invalid...)
			}
		}
		var err error
		if q.current.victory != nil {
			err = store.stageVictory(ctx, *q.current.victory)
		} else {
			err = store.stageDrops(ctx, q.current.drops)
		}
		if err != nil {
			if !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrConflict) {
				return errors.Join(append(invalid, err)...)
			}
			invalid = append(invalid, err)
		}
		q.current = nil
		q.unstaged.Add(-1)
	}
	return errors.Join(append(invalid, ctx.Err())...)
}
