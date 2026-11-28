package backend

import (
	"strings"
	"time"

	"github.com/adhocore/gronx"
)

// UTC minutes since 0001-01-01 cover MySQL's entire DATETIME range and fit
// exactly in a JSON number. IDs zero and one keep their existing meanings.
const calendarEpoch = -62135596800

func normalizeScoreboardCron(expression string) (string, error) {
	if len(expression) > 128 {
		return "", ErrInvalid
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
		return "", ErrInvalid
	}
	return expression, nil
}

func calendarWindowID(start time.Time) uint64 {
	return uint64((start.Unix()-calendarEpoch)/60) + 2
}

func calendarWindowStart(id uint64) time.Time {
	return time.Unix(int64(id-2)*60+calendarEpoch, 0).UTC()
}

func nextCalendarBoundary(expression string, after time.Time) (time.Time, error) {
	return gronx.NextTickAfter(expression, after.UTC().Truncate(time.Minute), false)
}

func calendarWindowAt(expression string, created, now time.Time) (uint64, error) {
	previous, err := gronx.PrevTickBefore(expression, now.UTC().Truncate(time.Minute), true)
	if err != nil {
		return 0, err
	}
	if previous.After(created) {
		return calendarWindowID(previous), nil
	}
	return 1, nil
}

func (clock scoreboardClock) calendarWindow(id uint64) (ScoreboardWindow, error) {
	if id == 0 || id > clock.current {
		return ScoreboardWindow{}, ErrNotFound
	}
	start := clock.created
	if id != 1 {
		start = calendarWindowStart(id)
		if !start.After(clock.created) {
			return ScoreboardWindow{}, ErrNotFound
		}
		due, err := gronx.New().IsDue(clock.cron, start)
		if err != nil {
			return ScoreboardWindow{}, err
		}
		if !due {
			return ScoreboardWindow{}, ErrNotFound
		}
	}
	end, err := nextCalendarBoundary(clock.cron, start)
	if err != nil {
		return ScoreboardWindow{}, err
	}
	return ScoreboardWindow{ID: id, StartsAt: start, EndsAt: &end, Closed: id < clock.current}, nil
}

func (clock scoreboardClock) previousCalendarWindow(id uint64) (uint64, error) {
	previous, err := gronx.PrevTickBefore(clock.cron, calendarWindowStart(id), false)
	if err != nil {
		return 0, err
	}
	if !previous.After(clock.created) {
		return 1, nil
	}
	return calendarWindowID(previous), nil
}
