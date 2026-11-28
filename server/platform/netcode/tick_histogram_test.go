package netcode

import (
	"math"
	"testing"
	"time"
)

func TestTickHistogramInclusiveBoundsAndOverflow(t *testing.T) {
	s := &Server{}
	durations := []time.Duration{0, 50 * time.Microsecond, 50*time.Microsecond + time.Nanosecond, time.Second, 2 * time.Second}
	var sum time.Duration
	for i, elapsed := range durations {
		s.tickDurations[i%len(s.tickDurations)].observe(elapsed)
		sum += elapsed
	}
	h := s.TickDurations()
	if h.Buckets[0].Count != 2 || h.Buckets[1].Count != 3 || h.Buckets[len(h.Buckets)-1].Count != 4 || h.Count != 5 ||
		math.Abs(h.SumSeconds-sum.Seconds()) > 1e-12 {
		t.Fatalf("incorrect histogram %+v", h)
	}
	for i := 1; i < len(h.Buckets); i++ {
		if h.Buckets[i].UpperBound <= h.Buckets[i-1].UpperBound || h.Buckets[i].Count < h.Buckets[i-1].Count {
			t.Fatalf("histogram is not cumulative at bucket %d", i)
		}
	}
}
