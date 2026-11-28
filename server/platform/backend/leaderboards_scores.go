package backend

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"slices"
)

type ScoreboardEntry struct {
	Character   string `json:"character_id"`
	Name        string `json:"name"`
	Score       int64  `json:"score"`
	Secondary   int64  `json:"secondary_score"`
	Rank        uint64 `json:"rank"`
	Submissions uint32 `json:"submissions"`
	revision    int64
}

type ScoreboardPage struct {
	Board   Scoreboard        `json:"board"`
	Window  ScoreboardWindow  `json:"window"`
	Entries []ScoreboardEntry `json:"entries"`
	Next    string            `json:"next_cursor,omitempty"`
}

type ScoreboardDirectory struct {
	Boards []Scoreboard `json:"boards"`
	Next   string       `json:"next_key,omitempty"`
}

type scorePosition struct {
	Character string
	Score     int64
	Secondary int64
}

type scoreCursor struct {
	BoardID  string
	WindowID uint64
	scorePosition
}

func (entry ScoreboardEntry) position() scorePosition {
	return scorePosition{Character: entry.Character, Score: entry.Score, Secondary: entry.Secondary}
}

func (s *Store) ListScoreboards(ctx context.Context, after string, limit int) (ScoreboardDirectory, error) {
	if after != "" && !ValidKey(after, 64) || limit < 1 || limit > 100 {
		return ScoreboardDirectory{}, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+scoreboardColumns+` FROM scoreboards
		WHERE board_key > $1 ORDER BY board_key LIMIT $2`, after, limit+1)
	if err != nil {
		return ScoreboardDirectory{}, err
	}
	defer rows.Close()
	directory := ScoreboardDirectory{Boards: make([]Scoreboard, 0, limit)}
	for rows.Next() {
		if len(directory.Boards) == limit {
			directory.Next = directory.Boards[limit-1].Key
			break
		}
		board, err := scanScoreboard(rows)
		if err != nil {
			return ScoreboardDirectory{}, err
		}
		directory.Boards = append(directory.Boards, board)
	}
	return directory, rows.Err()
}

// ScoreboardEntries lists one board by public key. Cursors are bound to its
// current instance and ordering. Each page reflects one database snapshot.
func (s *Store) ScoreboardEntries(ctx context.Context, key, after string, limit int) (ScoreboardPage, error) {
	return s.scoreboardEntries(ctx, key, nil, after, limit)
}

// ScoreboardEntriesInWindow lists the requested open or closed window.
func (s *Store) ScoreboardEntriesInWindow(ctx context.Context, key string, window uint64, after string, limit int) (ScoreboardPage, error) {
	return s.scoreboardEntries(ctx, key, &window, after, limit)
}

func (s *Store) scoreboardEntries(ctx context.Context, key string, windowID *uint64, after string, limit int) (ScoreboardPage, error) {
	if len(after) > 512 || limit < 1 || limit > 100 {
		return ScoreboardPage{}, ErrInvalid
	}
	var cursor scoreCursor
	if after != "" {
		data, err := base64.RawURLEncoding.DecodeString(after)
		if err != nil || json.Unmarshal(data, &cursor) != nil || !validScoreboardID(cursor.BoardID) ||
			!ValidKey(cursor.Character, 64) || !validScore(cursor.Score) || !validScore(cursor.Secondary) ||
			windowID != nil && *windowID != cursor.WindowID {
			return ScoreboardPage{}, ErrInvalid
		}
		windowID = &cursor.WindowID
	}
	return readScoreboard(ctx, s, key, func(tx *sql.Tx, board Scoreboard, clock scoreboardClock) (ScoreboardPage, error) {
		var position *scorePosition
		if after != "" {
			if cursor.BoardID != board.ID {
				return ScoreboardPage{}, ErrInvalid
			}
			position = &cursor.scorePosition
		}
		window, err := clock.selectedWindow(windowID)
		if err != nil {
			return ScoreboardPage{}, err
		}
		entries, err := queryScoreboardEntries(ctx, tx, board, window.ID, position, false, limit+1)
		if err != nil {
			return ScoreboardPage{}, err
		}
		if err := setScoreRanks(ctx, tx, board, window.ID, entries, position == nil); err != nil {
			return ScoreboardPage{}, err
		}
		page := ScoreboardPage{Board: board, Window: window, Entries: entries}
		if len(entries) > limit {
			page.Entries = entries[:limit]
			data, err := json.Marshal(scoreCursor{BoardID: board.ID, WindowID: window.ID, scorePosition: entries[limit-1].position()})
			if err != nil {
				return ScoreboardPage{}, err
			}
			page.Next = base64.RawURLEncoding.EncodeToString(data)
		}
		return page, nil
	})
}

// ScoreboardAround returns a bounded window containing the selected character.
// Near the top or bottom the available entries fill the other side.
func (s *Store) ScoreboardAround(ctx context.Context, key, character string, limit int) (ScoreboardPage, error) {
	return s.scoreboardAround(ctx, key, character, nil, limit)
}

// ScoreboardAroundInWindow ranks the character within an open or closed window.
func (s *Store) ScoreboardAroundInWindow(ctx context.Context, key, character string, window uint64, limit int) (ScoreboardPage, error) {
	return s.scoreboardAround(ctx, key, character, &window, limit)
}

func (s *Store) scoreboardCharacter(ctx context.Context, key, character string, windowID *uint64) (ScoreboardPage, error) {
	if !ValidKey(character, 64) {
		return ScoreboardPage{}, ErrInvalid
	}
	return readScoreboard(ctx, s, key, func(tx *sql.Tx, board Scoreboard, clock scoreboardClock) (ScoreboardPage, error) {
		window, err := clock.selectedWindow(windowID)
		if err != nil {
			return ScoreboardPage{}, err
		}
		page := ScoreboardPage{Board: board, Window: window, Entries: []ScoreboardEntry{}}
		entry, err := scoreboardEntryAt(ctx, tx, board.ID, window.ID, character)
		if err == ErrNotFound {
			return page, nil
		}
		if err != nil {
			return ScoreboardPage{}, err
		}
		page.Entries = append(page.Entries, entry)
		return page, setScoreRanks(ctx, tx, board, window.ID, page.Entries, false)
	})
}

func (s *Store) scoreboardAround(ctx context.Context, key, character string, windowID *uint64, limit int) (ScoreboardPage, error) {
	if !ValidKey(character, 64) || limit < 1 || limit > 100 {
		return ScoreboardPage{}, ErrInvalid
	}
	return readScoreboard(ctx, s, key, func(tx *sql.Tx, board Scoreboard, clock scoreboardClock) (ScoreboardPage, error) {
		window, err := clock.selectedWindow(windowID)
		if err != nil {
			return ScoreboardPage{}, err
		}
		at, err := scoreboardEntryAt(ctx, tx, board.ID, window.ID, character)
		if err != nil {
			return ScoreboardPage{}, err
		}
		position := at.position()
		before, err := queryScoreboardEntries(ctx, tx, board, window.ID, &position, true, limit-1)
		if err != nil {
			return ScoreboardPage{}, err
		}
		after, err := queryScoreboardEntries(ctx, tx, board, window.ID, &position, false, limit-1)
		if err != nil {
			return ScoreboardPage{}, err
		}
		takeBefore := min((limit-1)/2, len(before))
		takeAfter := min(limit-1-takeBefore, len(after))
		takeBefore = min(limit-1-takeAfter, len(before))
		entries := before[:takeBefore]
		slices.Reverse(entries)
		entries = append(entries, at)
		entries = append(entries, after[:takeAfter]...)
		if err := setScoreRanks(ctx, tx, board, window.ID, entries, false); err != nil {
			return ScoreboardPage{}, err
		}
		return ScoreboardPage{Board: board, Window: window, Entries: entries}, nil
	})
}

func readScoreboard[T any](ctx context.Context, s *Store, key string, read func(*sql.Tx, Scoreboard, scoreboardClock) (T, error)) (T, error) {
	var zero T
	if !ValidKey(key, 64) {
		return zero, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	board, err := scoreboardByKey(ctx, tx, key)
	if err != nil {
		return zero, err
	}
	clock, err := readScoreboardClock(ctx, tx, board)
	if err != nil {
		return zero, err
	}
	page, err := read(tx, board, clock)
	if err != nil {
		return zero, err
	}
	return page, tx.Commit()
}

const scoreboardEntrySource = ` FROM scoreboard_entries e JOIN characters c ON c.id = e.character_id`

const scoreboardEntryQuery = `SELECT e.character_id, c.name, e.published_score, e.published_secondary_score,
	e.submissions, COALESCE(e.historical_revision, e.revision)` + scoreboardEntrySource

func scoreboardEntryAt(ctx context.Context, tx *sql.Tx, boardID string, windowID uint64, character string) (ScoreboardEntry, error) {
	return scanScoreboardEntry(tx.QueryRowContext(ctx, scoreboardEntryQuery+
		` WHERE e.board_id = $1 AND e.window_id = $2 AND e.character_id = $3 AND e.published_active`, boardID, windowID, character))
}

func queryScoreboardEntries(ctx context.Context, tx *sql.Tx, board Scoreboard, windowID uint64, position *scorePosition, before bool, limit int) ([]ScoreboardEntry, error) {
	if limit == 0 {
		return []ScoreboardEntry{}, nil
	}
	query := scoreboardEntryQuery + " WHERE e.board_id = $1 AND e.window_id = $2 AND e.published_active"
	args := []any{board.ID, windowID}
	pageSize := "$3"
	if position != nil {
		query += " AND " + scoreBoundary(board.Order, before)
		args = appendScoreBoundaryArgs(args, *position)
		pageSize = "$6"
	}
	query += " ORDER BY " + scoreOrdering(board.Order, before, "e.published_score", "e.published_secondary_score") + " LIMIT " + pageSize
	return readScoreboardEntries(ctx, tx, limit, query, append(args, limit)...)
}

func readScoreboardEntries(ctx context.Context, tx *sql.Tx, limit int, query string, args ...any) ([]ScoreboardEntry, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make([]ScoreboardEntry, 0, limit)
	for rows.Next() {
		entry, err := scanScoreboardEntry(rows)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func scanScoreboardEntry(row rowScanner) (ScoreboardEntry, error) {
	var entry ScoreboardEntry
	err := row.Scan(&entry.Character, &entry.Name, &entry.Score, &entry.Secondary, &entry.Submissions, &entry.revision)
	if IsMissing(err) {
		return ScoreboardEntry{}, ErrNotFound
	}
	return entry, err
}

func scoreOrdering(order ScoreboardOrder, reversed bool, score, secondary string) string {
	scores, id := "DESC", "ASC"
	if (order == ScoreAscending) != reversed {
		scores = "ASC"
	}
	if reversed {
		id = "DESC"
	}
	return score + " " + scores + ", " + secondary + " " + scores + ", e.character_id " + id
}

func scoreBoundary(order ScoreboardOrder, before bool) string {
	scores, id := "<", ">"
	if (order == ScoreAscending) != before {
		scores = ">"
	}
	if before {
		id = "<"
	}
	return "(e.published_score " + scores + " $3 OR (e.published_score = $3 AND (e.published_secondary_score " + scores +
		" $4 OR (e.published_secondary_score = $4 AND e.character_id " + id + " $5))))"
}

func appendScoreBoundaryArgs(args []any, position scorePosition) []any {
	return append(args, position.Score, position.Secondary, position.Character)
}

func setScoreRanks(ctx context.Context, tx *sql.Tx, board Scoreboard, windowID uint64, entries []ScoreboardEntry, startsAtTop bool) error {
	var ahead uint64
	if len(entries) != 0 && !startsAtTop {
		first := entries[0].position()
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM scoreboard_entries e
			WHERE e.board_id = $1 AND e.window_id = $2 AND e.published_active AND `+
			scoreBoundary(board.Order, true), appendScoreBoundaryArgs([]any{board.ID, windowID}, first)...).Scan(&ahead); err != nil {
			return err
		}
	}
	for i := range entries {
		entries[i].Rank = ahead + uint64(i) + 1
	}
	return nil
}
