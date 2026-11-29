package netcode

import (
	"container/list"
	"fmt"
)

// RegionUpdate is a prepared, indivisible update of a regional view. Commit
// advances its source projection after the caller accepts the complete batch.
type RegionUpdate struct {
	Changes []RegionChange
	Commit  func()
}

// RegionUpdateCost charges the existing record accounting for all upserts and
// removals. Room and per-seat delivery budgets also apply when sending them.
type RegionUpdateCost struct {
	Records int
	Bytes   int64
}

func MeasureRegionUpdate(changes []RegionChange) RegionUpdateCost {
	cost := RegionUpdateCost{Records: len(changes)}
	for _, change := range changes {
		cost.Bytes += int64(change.Record.budgetSize())
	}
	return cost
}

func (cost RegionUpdateCost) fits(limit RegionUpdateCost) bool {
	return cost.Records <= limit.Records && cost.Bytes <= limit.Bytes
}

// RegionUpdateQueue coalesces requests by key and publishes whole updates in
// FIFO order within each lane. Removals take precedence over growth. The room's
// authoritative tick loop owns the queue.
type RegionUpdateQueue struct {
	lanes   [2]list.List
	pending map[string]*list.Element
}

const (
	retiring = iota
	updating
)

type queuedRegionUpdate struct {
	key  string
	lane int
}

// RegionUpdateRequest is an uncommitted request in a regional projection queue.
type RegionUpdateRequest struct {
	Key    string
	Remove bool
}

// Pending copies current requests in their publication order. A restored world
// can rebuild a queue by scheduling the requests in this order.
func (q *RegionUpdateQueue) Pending() []RegionUpdateRequest {
	if len(q.pending) == 0 {
		return nil
	}
	requests := make([]RegionUpdateRequest, 0, len(q.pending))
	for lane := range q.lanes {
		for item := q.lanes[lane].Front(); item != nil; item = item.Next() {
			request := item.Value.(queuedRegionUpdate)
			requests = append(requests, RegionUpdateRequest{Key: request.key, Remove: request.lane == retiring})
		}
	}
	return requests
}

func (q *RegionUpdateQueue) Schedule(key string, remove bool) {
	if q.pending == nil {
		q.pending = make(map[string]*list.Element)
	}
	lane := updating
	if remove {
		lane = retiring
	}
	if prior := q.pending[key]; prior != nil {
		old := prior.Value.(queuedRegionUpdate)
		if old.lane == lane {
			return
		}
		q.lanes[old.lane].Remove(prior)
	}
	q.pending[key] = q.lanes[lane].PushBack(queuedRegionUpdate{key, lane})
}

func (q *RegionUpdateQueue) Cancel(key string) {
	if item := q.pending[key]; item != nil {
		q.lanes[item.Value.(queuedRegionUpdate).lane].Remove(item)
		delete(q.pending, key)
	}
}

// Flush leaves the first deferred update at the head of the queue to avoid
// starving large roots. Prepare must leave the published projection unchanged
// until its Commit callback runs. A prepare error leaves the entire batch queued.
func (q *RegionUpdateQueue) Flush(limit RegionUpdateCost,
	prepare func(key string, remove bool) (RegionUpdate, error),
) ([]RegionChange, error) {
	type accepted struct {
		key    string
		commit func()
	}
	var acceptedUpdates []accepted
	var changes []RegionChange
	remaining := limit
drain:
	for lane := range q.lanes {
		for item := q.lanes[lane].Front(); item != nil; item = item.Next() {
			request := item.Value.(queuedRegionUpdate)
			update, err := prepare(request.key, request.lane == retiring)
			if err != nil {
				return nil, err
			}
			cost := MeasureRegionUpdate(update.Changes)
			if !cost.fits(limit) {
				return nil, fmt.Errorf("regional update %q needs %d records and %d bytes; tick budget is %d records and %d bytes",
					request.key, cost.Records, cost.Bytes, limit.Records, limit.Bytes)
			}
			if !cost.fits(remaining) {
				break drain
			}
			remaining.Records -= cost.Records
			remaining.Bytes -= cost.Bytes
			changes = append(changes, update.Changes...)
			acceptedUpdates = append(acceptedUpdates, accepted{request.key, update.Commit})
		}
	}
	for _, update := range acceptedUpdates {
		q.Cancel(update.key)
		if update.commit != nil {
			update.commit()
		}
	}
	return changes, nil
}
