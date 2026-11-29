package scoreboards

import (
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/schedule"
)

func TestScoreboardCalendarBoundaries(t *testing.T) {
	february := func(year, day int) time.Time { return time.Date(year, time.February, day, 0, 0, 0, 0, time.UTC) }
	for _, test := range []struct {
		name, expression string
		start, end       time.Time
	}{
		{"last of month", "0 0 L * *", time.Date(2024, time.January, 31, 0, 0, 0, 0, time.UTC), february(2024, 29)},
		{"century leap rule", "0 0 29 FEB *", february(2096, 29), february(2104, 29)},
		{"named weekday range", "0 22 * * MON-FRI", time.Date(2025, time.January, 3, 22, 0, 0, 0, time.UTC), time.Date(2025, time.January, 6, 22, 0, 0, 0, time.UTC)},
	} {
		t.Run(test.name, func(t *testing.T) {
			expression, err := schedule.NormalizeCron(test.expression)
			if err != nil {
				t.Fatal(err)
			}
			end, err := schedule.NextCron(expression, test.start)
			if err != nil || !end.Equal(test.end) {
				t.Fatalf("next scheduled boundary %v, %v, want %v", end, err, test.end)
			}
			created := test.start.Add(-time.Minute)
			before, err := calendarWindowAt(expression, created, end.Add(-time.Nanosecond))
			if err != nil || !calendarWindowStart(before).Equal(test.start) {
				t.Fatalf("previous scheduled boundary %v, %v, want %v", calendarWindowStart(before), err, test.start)
			}
			current, err := calendarWindowAt(expression, created, end)
			if err != nil || !calendarWindowStart(current).Equal(end) {
				t.Fatalf("exact scheduled boundary %v, %v, want %v", calendarWindowStart(current), err, end)
			}
		})
	}
}
