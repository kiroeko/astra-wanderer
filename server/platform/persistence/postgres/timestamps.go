package postgres

import "time"

// PostgreSQL stores receipts on microsecond boundaries. The smallest
// representable instant at or after the filter preserves both >= and <.
func CeilMicrosecond(at time.Time) time.Time {
	floor := at.Truncate(time.Microsecond)
	if at.Equal(floor) {
		return floor
	}
	return floor.Add(time.Microsecond)
}
