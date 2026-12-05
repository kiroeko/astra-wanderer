package schedule

import (
	"testing"
	"time"
)

func TestWindowIncludesOpeningAndExcludesClosing(t *testing.T) {
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	if !Valid(&start, &end) || Valid(&end, &start) || Valid(&start, &start) || Valid(new(time.Time), nil) {
		t.Fatal("time window validation accepted invalid bounds")
	}
	for _, tc := range []struct {
		name       string
		at         time.Time
		start, end *time.Time
		want       bool
	}{
		{"before opening", start.Add(-time.Nanosecond), &start, &end, false},
		{"opening", start, &start, &end, true},
		{"before closing", end.Add(-time.Nanosecond), &start, &end, true},
		{"closing", end, &start, &end, false},
		{"unbounded", start, nil, nil, true},
		{"open start", end, nil, &end, false},
		{"open end", end, &start, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !Valid(tc.start, tc.end) || Contains(tc.at, tc.start, tc.end) != tc.want {
				t.Fatalf("wrong availability at %s", tc.at)
			}
		})
	}
}
