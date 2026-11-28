// Package schedule implements the UTC boundaries shared by scoreboards and tournament series.
package schedule

import (
	"errors"
	"strings"
	"time"

	"github.com/adhocore/gronx"
)

var ErrInvalidCron = errors.New("invalid UTC cron schedule")

// NormalizeCron accepts five cron fields and common calendar aliases.
func NormalizeCron(expression string) (string, error) {
	if len(expression) > 128 {
		return "", ErrInvalidCron
	}
	expression = strings.ToUpper(strings.Join(strings.Fields(expression), " "))
	switch expression {
	case "":
		return "", nil
	case "@YEARLY", "@ANNUALLY":
		expression = "0 0 1 1 *"
	case "@MONTHLY":
		expression = "0 0 1 * *"
	case "@WEEKLY":
		expression = "0 0 * * 0"
	case "@DAILY", "@MIDNIGHT":
		expression = "0 0 * * *"
	case "@HOURLY":
		expression = "0 * * * *"
	}
	if strings.Count(expression, " ") != 4 || !gronx.IsValid(expression) {
		return "", ErrInvalidCron
	}
	return expression, nil
}

// NextCron returns the first boundary strictly after the supplied instant.
func NextCron(expression string, after time.Time) (time.Time, error) {
	return gronx.NextTickAfter(expression, after.UTC().Truncate(time.Minute), false)
}

// PreviousCron returns the last boundary before the instant. Include the
// current UTC minute when resolving the window containing the instant.
func PreviousCron(expression string, before time.Time, includeMinute bool) (time.Time, error) {
	return gronx.PrevTickBefore(expression, before.UTC().Truncate(time.Minute), includeMinute)
}

func IsCronBoundary(expression string, start time.Time) (bool, error) {
	return gronx.New().IsDue(expression, start.UTC())
}

// BucketStart returns the UTC Unix second of a fixed-width bucket. The caller
// supplies a positive width and an offset in [0, width).
func BucketStart(seconds, width, offset int64) int64 {
	remainder := (seconds - offset) % width
	if remainder < 0 {
		remainder += width
	}
	return seconds - remainder
}
