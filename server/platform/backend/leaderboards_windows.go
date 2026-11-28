package backend

import (
	"context"
	"database/sql"
	"time"
)

type ScoreboardWindow struct {
	ID       uint64     `json:"id"`
	StartsAt time.Time  `json:"starts_at"`
	EndsAt   *time.Time `json:"ends_at,omitempty"`
	Closed   bool       `json:"closed"`
}

type ScoreboardWindowsPage struct {
	Board      Scoreboard         `json:"board"`
	Current    ScoreboardWindow   `json:"current"`
	Closed     []ScoreboardWindow `json:"closed"`
	NextBefore uint64             `json:"next_before,omitempty"`
}

type scoreboardClock struct {
	created time.Time
	first   int64
	width   int64
	current uint64
}

func readScoreboardClock(ctx context.Context, query rowQuery, board Scoreboard) (scoreboardClock, error) {
	clock := scoreboardClock{created: board.CreatedAt, width: int64(board.ResetSeconds)}
	if clock.width == 0 {
		return clock, nil
	}
	var now time.Time
	if err := query.QueryRowContext(ctx, "SELECT UTC_TIMESTAMP(6)").Scan(&now); err != nil {
		return scoreboardClock{}, err
	}
	if now.Before(board.CreatedAt) {
		now = board.CreatedAt
	}
	offset := int64(board.ResetOffsetSeconds)
	clock.first = utcBucketStart(board.CreatedAt.Unix(), clock.width, offset)
	active := utcBucketStart(now.Unix(), clock.width, offset)
	clock.current = 1 + uint64((active-clock.first)/clock.width)
	return clock, nil
}

func utcBucketStart(seconds, width, offset int64) int64 {
	remainder := (seconds - offset) % width
	if remainder < 0 {
		remainder += width
	}
	return seconds - remainder
}

func (clock scoreboardClock) window(id uint64) (ScoreboardWindow, error) {
	if clock.width == 0 {
		if id != 0 {
			return ScoreboardWindow{}, ErrNotFound
		}
		return ScoreboardWindow{StartsAt: clock.created}, nil
	}
	if id == 0 || id > clock.current {
		return ScoreboardWindow{}, ErrNotFound
	}
	boundary := clock.first + int64(id-1)*clock.width
	start, end := time.Unix(boundary, 0).UTC(), time.Unix(boundary+clock.width, 0).UTC()
	if start.Before(clock.created) {
		start = clock.created
	}
	return ScoreboardWindow{ID: id, StartsAt: start, EndsAt: &end, Closed: id < clock.current}, nil
}

func (clock scoreboardClock) selectedWindow(id *uint64) (ScoreboardWindow, error) {
	if id == nil {
		return clock.window(clock.current)
	}
	return clock.window(*id)
}

// CurrentScoreboardWindow gives the authority the window it should attach to a
// new attempt. A later submission must still verify that the window is open.
func (s *Store) CurrentScoreboardWindow(ctx context.Context, boardID string) (ScoreboardWindow, error) {
	if !validScoreboardID(boardID) {
		return ScoreboardWindow{}, ErrInvalid
	}
	board, err := scanScoreboard(s.db.QueryRowContext(ctx, `SELECT `+scoreboardColumns+` FROM scoreboards WHERE id = ?`, boardID))
	if err != nil {
		return ScoreboardWindow{}, err
	}
	clock, err := readScoreboardClock(ctx, s.db, board)
	if err != nil {
		return ScoreboardWindow{}, err
	}
	return clock.window(clock.current)
}

// ScoreboardWindows lists closed windows newest first. before is exclusive;
// zero starts immediately before the current window.
func (s *Store) ScoreboardWindows(ctx context.Context, key string, before uint64, limit int) (ScoreboardWindowsPage, error) {
	if limit < 1 || limit > 100 {
		return ScoreboardWindowsPage{}, ErrInvalid
	}
	return readScoreboard(ctx, s, key, func(_ *sql.Tx, board Scoreboard, clock scoreboardClock) (ScoreboardWindowsPage, error) {
		page := ScoreboardWindowsPage{Board: board, Closed: make([]ScoreboardWindow, 0, limit)}
		current, err := clock.window(clock.current)
		if err != nil {
			return ScoreboardWindowsPage{}, err
		}
		page.Current = current
		if before > clock.current {
			return ScoreboardWindowsPage{}, ErrNotFound
		}
		if before == 0 {
			before = clock.current
		}
		for next := before; next > 1 && len(page.Closed) < limit; {
			next--
			window, err := clock.window(next)
			if err != nil {
				return ScoreboardWindowsPage{}, err
			}
			page.Closed = append(page.Closed, window)
			if len(page.Closed) == limit && next > 1 {
				page.NextBefore = next
			}
		}
		return page, nil
	})
}
