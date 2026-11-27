package backend

import (
	"context"
	"errors"
	"sync"
	"time"

	netcode "github.com/kiroeko/astra-wanderer/server"
)

// RewardQueue transfers trusted victory intents out of the tick loop. Only the
// MySQL receipt reports a reward as granted. A failed write keeps its intent.
type RewardQueue struct {
	jobs    chan Victory
	mu      sync.Mutex
	current *Victory
}

func NewRewardQueue() *RewardQueue { return &RewardQueue{jobs: make(chan Victory, 256)} }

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
			select {
			case q.jobs <- result:
				return nil
			default:
				return errors.New("battle settlement queue is full")
			}
		}
		return nil
	}
}

func (q *RewardQueue) Flush(ctx context.Context, store *Store) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	for ctx.Err() == nil {
		if q.current == nil {
			select {
			case job := <-q.jobs:
				q.current = &job
			default:
				return nil
			}
		}
		if err := store.AwardVictory(ctx, *q.current); err != nil {
			return err
		}
		q.current = nil
	}
	return ctx.Err()
}
