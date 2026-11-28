package schedule

import (
	"testing"
	"time"
)

func TestCronAndBucketsUseUTC(t *testing.T) {
	expression, err := NormalizeCron("  @monthly ")
	if err != nil || expression != "0 0 1 * *" {
		t.Fatalf("normalize monthly = %q, %v", expression, err)
	}
	end := time.Date(2024, time.March, 1, 0, 0, 0, 0, time.UTC)
	input := end.In(time.FixedZone("Far west", -7*60*60))
	previous, err := PreviousCron(expression, input, true)
	if err != nil || !previous.Equal(end) || previous.Location() != time.UTC {
		t.Fatalf("boundary in a different local zone = %v, %v", previous, err)
	}
	next, err := NextCron(expression, previous)
	if err != nil || !next.Equal(end.AddDate(0, 1, 0)) {
		t.Fatalf("next boundary after exact rollover = %v, %v", next, err)
	}
	if got := BucketStart(-3, 10, 2); got != -8 {
		t.Fatalf("fixed bucket before the Unix epoch = %d, want -8", got)
	}
}
