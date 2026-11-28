package backend

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"slices"
)

type ScoreboardEntry struct {
	Character string `json:"character_id"`
	Name      string `json:"name"`
	Score     int64  `json:"score"`
	Secondary int64  `json:"secondary_score"`
	Rank      uint64 `json:"rank"`
}

type ScoreboardPage struct {
	Board   Scoreboard        `json:"board"`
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
	BoardID string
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
		WHERE board_key > ? ORDER BY board_key LIMIT ?`, after, limit+1)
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
	if len(after) > 512 || limit < 1 || limit > 100 {
		return ScoreboardPage{}, ErrInvalid
	}
	var cursor scoreCursor
	if after != "" {
		data, err := base64.RawURLEncoding.DecodeString(after)
		if err != nil || json.Unmarshal(data, &cursor) != nil || !validScoreboardID(cursor.BoardID) ||
			!ValidKey(cursor.Character, 64) || !validScore(cursor.Score) || !validScore(cursor.Secondary) {
			return ScoreboardPage{}, ErrInvalid
		}
	}
	return s.readScoreboard(ctx, key, func(tx *sql.Tx, board Scoreboard) (ScoreboardPage, error) {
		var position *scorePosition
		if after != "" {
			if cursor.BoardID != board.ID {
				return ScoreboardPage{}, ErrInvalid
			}
			position = &cursor.scorePosition
		}
		entries, err := queryScoreboardEntries(ctx, tx, board, position, false, limit+1)
		if err != nil {
			return ScoreboardPage{}, err
		}
		if err := setScoreRanks(ctx, tx, board, entries, position == nil); err != nil {
			return ScoreboardPage{}, err
		}
		page := ScoreboardPage{Board: board, Entries: entries}
		if len(entries) > limit {
			page.Entries = entries[:limit]
			data, err := json.Marshal(scoreCursor{BoardID: board.ID, scorePosition: entries[limit-1].position()})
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
	if !ValidKey(character, 64) || limit < 1 || limit > 100 {
		return ScoreboardPage{}, ErrInvalid
	}
	return s.readScoreboard(ctx, key, func(tx *sql.Tx, board Scoreboard) (ScoreboardPage, error) {
		at, err := scanScoreboardEntry(tx.QueryRowContext(ctx, scoreboardEntryQuery+` WHERE e.board_id = ? AND e.character_id = ?`,
			board.ID, character))
		if err != nil {
			return ScoreboardPage{}, err
		}
		position := at.position()
		before, err := queryScoreboardEntries(ctx, tx, board, &position, true, limit-1)
		if err != nil {
			return ScoreboardPage{}, err
		}
		after, err := queryScoreboardEntries(ctx, tx, board, &position, false, limit-1)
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
		if err := setScoreRanks(ctx, tx, board, entries, false); err != nil {
			return ScoreboardPage{}, err
		}
		return ScoreboardPage{Board: board, Entries: entries}, nil
	})
}

func (s *Store) readScoreboard(ctx context.Context, key string, read func(*sql.Tx, Scoreboard) (ScoreboardPage, error)) (ScoreboardPage, error) {
	if !ValidKey(key, 64) {
		return ScoreboardPage{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return ScoreboardPage{}, err
	}
	defer tx.Rollback()
	board, err := scoreboardByKey(ctx, tx, key)
	if err != nil {
		return ScoreboardPage{}, err
	}
	page, err := read(tx, board)
	if err != nil {
		return ScoreboardPage{}, err
	}
	return page, tx.Commit()
}

const scoreboardEntryQuery = `SELECT e.character_id, c.name, e.score, e.secondary_score
	FROM scoreboard_entries e JOIN characters c ON c.id = e.character_id`

func queryScoreboardEntries(ctx context.Context, tx *sql.Tx, board Scoreboard, position *scorePosition, before bool, limit int) ([]ScoreboardEntry, error) {
	entries := make([]ScoreboardEntry, 0, limit)
	if limit == 0 {
		return entries, nil
	}
	query := scoreboardEntryQuery + " WHERE e.board_id = ?"
	args := []any{board.ID}
	if position != nil {
		query += " AND " + scoreBoundary(board.Order, before)
		args = appendScoreBoundaryArgs(args, *position)
	}
	query += " ORDER BY " + scoreOrdering(board.Order, before) + " LIMIT ?"
	rows, err := tx.QueryContext(ctx, query, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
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
	err := row.Scan(&entry.Character, &entry.Name, &entry.Score, &entry.Secondary)
	if IsMissing(err) {
		return ScoreboardEntry{}, ErrNotFound
	}
	return entry, err
}

func scoreOrdering(order ScoreboardOrder, reversed bool) string {
	scores, id := "DESC", "ASC"
	if (order == ScoreAscending) != reversed {
		scores = "ASC"
	}
	if reversed {
		id = "DESC"
	}
	return "e.score " + scores + ", e.secondary_score " + scores + ", e.character_id " + id
}

func scoreBoundary(order ScoreboardOrder, before bool) string {
	scores, id := "<", ">"
	if (order == ScoreAscending) != before {
		scores = ">"
	}
	if before {
		id = "<"
	}
	return "(e.score " + scores + " ? OR (e.score = ? AND (e.secondary_score " + scores +
		" ? OR (e.secondary_score = ? AND e.character_id " + id + " ?))))"
}

func appendScoreBoundaryArgs(args []any, position scorePosition) []any {
	return append(args, position.Score, position.Score, position.Secondary, position.Secondary, position.Character)
}

func setScoreRanks(ctx context.Context, tx *sql.Tx, board Scoreboard, entries []ScoreboardEntry, startsAtTop bool) error {
	var ahead uint64
	if len(entries) != 0 && !startsAtTop {
		first := entries[0].position()
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM scoreboard_entries e WHERE e.board_id = ? AND `+
			scoreBoundary(board.Order, true), appendScoreBoundaryArgs([]any{board.ID}, first)...).Scan(&ahead); err != nil {
			return err
		}
	}
	for i := range entries {
		entries[i].Rank = ahead + uint64(i) + 1
	}
	return nil
}
