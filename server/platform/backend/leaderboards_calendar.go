package backend

import (
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/schedule"
)

// UTC minutes since 0001-01-01 fit exactly in a JSON number throughout
// the supported schedule range. IDs zero and one retain their own meanings.
const calendarEpoch = -62135596800

func calendarWindowID(start time.Time) uint64 {
	return uint64((start.Unix()-calendarEpoch)/60) + 2
}

func calendarWindowStart(id uint64) time.Time {
	return time.Unix(int64(id-2)*60+calendarEpoch, 0).UTC()
}

func calendarWindowAt(expression string, created, now time.Time) (uint64, error) {
	previous, err := schedule.PreviousCron(expression, now, true)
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
		due, err := schedule.IsCronBoundary(clock.cron, start)
		if err != nil {
			return ScoreboardWindow{}, err
		}
		if !due {
			return ScoreboardWindow{}, ErrNotFound
		}
	}
	end, err := schedule.NextCron(clock.cron, start)
	if err != nil {
		return ScoreboardWindow{}, err
	}
	return ScoreboardWindow{ID: id, StartsAt: start, EndsAt: &end, Closed: id < clock.current}, nil
}

func (clock scoreboardClock) previousCalendarWindow(id uint64) (uint64, error) {
	previous, err := schedule.PreviousCron(clock.cron, calendarWindowStart(id), false)
	if err != nil {
		return 0, err
	}
	if !previous.After(clock.created) {
		return 1, nil
	}
	return calendarWindowID(previous), nil
}
