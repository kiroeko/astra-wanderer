package backend

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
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
	BoardID  string         `json:"board"`
	WindowID uint64         `json:"window"`
	Order    scoring.Order  `json:"order"`
	Position *scorePosition `json:"position,omitempty"`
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
		data, err := base64.RawURLEncoding.Strict().DecodeString(after)
		if err != nil || json.Unmarshal(data, &cursor) != nil || !validScoreboardID(cursor.BoardID) ||
			cursor.Order != scoring.Ascending && cursor.Order != scoring.Descending ||
			windowID != nil && *windowID != cursor.WindowID {
			return ScoreboardPage{}, ErrInvalid
		}
		if p := cursor.Position; p != nil && (!ValidKey(p.Character, 64) || !scoring.Valid(p.Score) || !scoring.Valid(p.Secondary)) {
			return ScoreboardPage{}, ErrInvalid
		}
		windowID = &cursor.WindowID
	}
	return readScoreboard(ctx, s, key, func(tx *sql.Tx, board Scoreboard, clock scoreboardClock) (ScoreboardPage, error) {
		if after != "" && (cursor.BoardID != board.ID || cursor.Order != board.Order) {
			return ScoreboardPage{}, ErrInvalid
		}
		window, err := clock.selectedWindow(windowID)
		if err != nil {
			return ScoreboardPage{}, err
		}
		return readScoreboardPage(ctx, tx, board, window, cursor.Position, limit, 0)
	})
}

// ScoreboardCursorFromRank creates a keyset cursor starting at the positive
// absolute rank. A nil window selects the current window. The cursor pins that
// window even at rank one and remains usable if its predecessor is later removed.
func (s *Store) ScoreboardCursorFromRank(ctx context.Context, key string, windowID *uint64, rank int64) (string, error) {
	if rank < 1 {
		return "", ErrInvalid
	}
	return readScoreboard(ctx, s, key, func(tx *sql.Tx, board Scoreboard, clock scoreboardClock) (string, error) {
		window, err := clock.selectedWindow(windowID)
		if err != nil {
			return "", err
		}
		position, err := scoreboardRankPredecessor(ctx, tx, board, window.ID, rank)
		if err != nil {
			return "", err
		}
		return encodeScoreCursor(board, window.ID, position)
	})
}

func (s *Store) scoreboardEntriesFromRank(ctx context.Context, key string, windowID *uint64, rank int64, limit int) (ScoreboardPage, error) {
	if rank < 1 || limit < 1 || limit > 100 {
		return ScoreboardPage{}, ErrInvalid
	}
	return readScoreboard(ctx, s, key, func(tx *sql.Tx, board Scoreboard, clock scoreboardClock) (ScoreboardPage, error) {
		window, err := clock.selectedWindow(windowID)
		if err != nil {
			return ScoreboardPage{}, err
		}
		position, err := scoreboardRankPredecessor(ctx, tx, board, window.ID, rank)
		if err != nil {
			return ScoreboardPage{}, err
		}
		return readScoreboardPage(ctx, tx, board, window, position, limit, rank)
	})
}

func scoreboardRankPredecessor(ctx context.Context, tx *sql.Tx, board Scoreboard, windowID uint64, rank int64) (*scorePosition, error) {
	if rank == 1 {
		return nil, nil
	}
	// Both score orders have a partial index on visible entries. The rank
	// seek reads only the ordering tuple. Following pages use strict keysets.
	query := `SELECT e.character_id, e.published_score, e.published_secondary_score
		FROM scoreboard_entries e WHERE e.board_id = $1 AND e.window_id = $2 AND e.published_active ORDER BY ` +
		scoreOrdering(board.Order, false, "e.published_score", "e.published_secondary_score") + ` LIMIT 1 OFFSET $3`
	var position scorePosition
	err := tx.QueryRowContext(ctx, query, board.ID, windowID, rank-2).Scan(&position.Character, &position.Score, &position.Secondary)
	if IsMissing(err) {
		return nil, ErrNotFound
	}
	return &position, err
}

func encodeScoreCursor(board Scoreboard, windowID uint64, position *scorePosition) (string, error) {
	data, err := json.Marshal(scoreCursor{BoardID: board.ID, WindowID: windowID, Order: board.Order, Position: position})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func readScoreboardPage(ctx context.Context, tx *sql.Tx, board Scoreboard, window ScoreboardWindow,
	position *scorePosition, limit int, knownRank int64,
) (ScoreboardPage, error) {
	entries, err := queryScoreboardEntries(ctx, tx, board, window.ID, position, false, limit+1)
	if err != nil {
		return ScoreboardPage{}, err
	}
	if knownRank > 0 {
		// The predecessor and the page were read under the same snapshot.
		// Ordinary continuation still recomputes ranks after intervening edits.
		rankScoreboardEntries(entries, uint64(knownRank)-1)
	} else if err := setScoreRanks(ctx, tx, board, window.ID, entries, position == nil); err != nil {
		return ScoreboardPage{}, err
	}
	page := ScoreboardPage{Board: board, Window: window, Entries: entries}
	if len(entries) > limit {
		page.Entries = entries[:limit]
		last := entries[limit-1].position()
		page.Next, err = encodeScoreCursor(board, window.ID, &last)
	}
	return page, err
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

func scoreOrdering(order scoring.Order, reversed bool, score, secondary string) string {
	scores, id := "DESC", "ASC"
	if (order == scoring.Ascending) != reversed {
		scores = "ASC"
	}
	if reversed {
		id = "DESC"
	}
	return score + " " + scores + ", " + secondary + " " + scores + ", e.character_id " + id
}

func scoreBoundary(order scoring.Order, before bool) string {
	scores, id := "<", ">"
	if (order == scoring.Ascending) != before {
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
	rankScoreboardEntries(entries, ahead)
	return nil
}

func rankScoreboardEntries(entries []ScoreboardEntry, ahead uint64) {
	for i := range entries {
		entries[i].Rank = ahead + uint64(i) + 1
	}
}
