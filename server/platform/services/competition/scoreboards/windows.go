package scoreboards

import (
	"context"
	"database/sql"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/schedule"
)

type Window struct {
	ID       uint64     `json:"id"`
	StartsAt time.Time  `json:"starts_at"`
	EndsAt   *time.Time `json:"ends_at,omitempty"`
	Closed   bool       `json:"closed"`
}

type WindowsPage struct {
	Board      Board    `json:"board"`
	Current    Window   `json:"current"`
	Closed     []Window `json:"closed"`
	NextBefore uint64   `json:"next_before,omitempty"`
}

type scoreboardClock struct {
	created time.Time
	first   int64
	width   int64
	current uint64
	cron    string
}

func readScoreboardClock(ctx context.Context, query rowQuery, board Board) (scoreboardClock, error) {
	clock := scoreboardClock{created: board.CreatedAt, width: int64(board.ResetSeconds), cron: board.ResetCron}
	if clock.width == 0 && clock.cron == "" {
		return clock, nil
	}
	var now time.Time
	if err := query.QueryRowContext(ctx, "SELECT statement_timestamp()").Scan(&now); err != nil {
		return scoreboardClock{}, err
	}
	if now.Before(board.CreatedAt) {
		now = board.CreatedAt
	}
	if clock.cron != "" {
		var err error
		clock.current, err = calendarWindowAt(clock.cron, clock.created, now)
		return clock, err
	}
	offset := int64(board.ResetOffsetSeconds)
	clock.first = schedule.BucketStart(board.CreatedAt.Unix(), clock.width, offset)
	active := schedule.BucketStart(now.Unix(), clock.width, offset)
	clock.current = 1 + uint64((active-clock.first)/clock.width)
	return clock, nil
}

func (clock scoreboardClock) window(id uint64) (Window, error) {
	if clock.cron != "" {
		return clock.calendarWindow(id)
	}
	if clock.width == 0 {
		if id != 0 {
			return Window{}, ErrNotFound
		}
		return Window{StartsAt: clock.created}, nil
	}
	if id == 0 || id > clock.current {
		return Window{}, ErrNotFound
	}
	boundary := clock.first + int64(id-1)*clock.width
	start, end := time.Unix(boundary, 0).UTC(), time.Unix(boundary+clock.width, 0).UTC()
	if start.Before(clock.created) {
		start = clock.created
	}
	return Window{ID: id, StartsAt: start, EndsAt: &end, Closed: id < clock.current}, nil
}

func (clock scoreboardClock) selectedWindow(id *uint64) (Window, error) {
	if id == nil {
		return clock.window(clock.current)
	}
	return clock.window(*id)
}

func (clock scoreboardClock) previousWindow(id uint64) (uint64, error) {
	if clock.cron != "" {
		return clock.previousCalendarWindow(id)
	}
	return id - 1, nil
}

// CurrentWindow gives the authority the window it should attach to a
// new attempt. A later submission must still verify that the window is open.
func (s Repository) CurrentWindow(ctx context.Context, boardID string) (Window, error) {
	if !ValidID(boardID) {
		return Window{}, ErrInvalid
	}
	board, err := scanScoreboard(s.db.QueryRowContext(ctx, `SELECT `+scoreboardColumns+` FROM scoreboards WHERE id = $1`, boardID))
	if err != nil {
		return Window{}, err
	}
	clock, err := readScoreboardClock(ctx, s.db, board)
	if err != nil {
		return Window{}, err
	}
	return clock.window(clock.current)
}

// Windows lists closed windows newest first. before is exclusive;
// zero starts immediately before the current window.
func (s Repository) Windows(ctx context.Context, key string, before uint64, limit int) (WindowsPage, error) {
	if limit < 1 || limit > 100 {
		return WindowsPage{}, ErrInvalid
	}
	return readScoreboard(ctx, s, key, func(_ *sql.Tx, board Board, clock scoreboardClock) (WindowsPage, error) {
		page := WindowsPage{Board: board, Closed: make([]Window, 0, limit)}
		current, err := clock.window(clock.current)
		if err != nil {
			return WindowsPage{}, err
		}
		page.Current = current
		if before == 0 {
			before = clock.current
		} else if before != clock.current {
			if _, err := clock.window(before); err != nil {
				return WindowsPage{}, err
			}
		}
		for before > 1 && len(page.Closed) < limit {
			next, err := clock.previousWindow(before)
			if err != nil {
				return WindowsPage{}, err
			}
			window, err := clock.window(next)
			if err != nil {
				return WindowsPage{}, err
			}
			page.Closed = append(page.Closed, window)
			before = next
		}
		if len(page.Closed) == limit && before > 1 {
			page.NextBefore = before
		}
		return page, nil
	})
}
