package netcode

import (
	"slices"
	"sync"
	"time"
)

var tickDurationBounds = [...]time.Duration{
	50 * time.Microsecond, 100 * time.Microsecond, 250 * time.Microsecond, 500 * time.Microsecond,
	time.Millisecond, 2 * time.Millisecond, 4 * time.Millisecond, 8 * time.Millisecond,
	12 * time.Millisecond, 16 * time.Millisecond, 20 * time.Millisecond, 33 * time.Millisecond,
	50 * time.Millisecond, 100 * time.Millisecond, 250 * time.Millisecond, time.Second,
}

type tickDurationShard struct {
	mu      sync.Mutex
	counts  [len(tickDurationBounds) + 1]uint64 // exclusive bins, with overflow last
	seconds float64
}

func (s *tickDurationShard) observe(elapsed time.Duration) {
	index, _ := slices.BinarySearch(tickDurationBounds[:], elapsed)
	s.mu.Lock()
	s.counts[index]++
	s.seconds += elapsed.Seconds()
	s.mu.Unlock()
}

type TickDurationBucket struct {
	UpperBound time.Duration
	Count      uint64 // inclusive cumulative count
}

type TickDurationHistogram struct {
	Buckets    [len(tickDurationBounds)]TickDurationBucket
	Count      uint64 // includes observations beyond the largest finite bound
	SumSeconds float64
}

// TickDurations covers successful simulation steps from every room on this host,
// including rooms which have since closed. A new Server starts at zero.
func (s *Server) TickDurations() TickDurationHistogram {
	var result TickDurationHistogram
	for i := range s.tickDurations {
		shard := &s.tickDurations[i]
		shard.mu.Lock()
		counts, seconds := shard.counts, shard.seconds
		shard.mu.Unlock()
		result.SumSeconds += seconds
		result.Count += counts[len(tickDurationBounds)]
		for index := range tickDurationBounds {
			result.Buckets[index].Count += counts[index]
		}
	}
	var cumulative uint64
	for i, bound := range tickDurationBounds {
		cumulative += result.Buckets[i].Count
		result.Buckets[i] = TickDurationBucket{UpperBound: bound, Count: cumulative}
	}
	result.Count += cumulative
	return result
}
