package schedule

import "time"

// Valid checks authored bounds. A nil bound leaves that end of the window open.
func Valid(start, end *time.Time) bool {
	return (start == nil || !start.IsZero()) && (end == nil || !end.IsZero()) &&
		(start == nil || end == nil || start.Before(*end))
}

// Contains uses an inclusive opening and an exclusive closing time.
func Contains(at time.Time, start, end *time.Time) bool {
	return (start == nil || !at.Before(*start)) && (end == nil || at.Before(*end))
}
