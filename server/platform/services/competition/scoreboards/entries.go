package scoreboards

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
)

type Entry struct {
	ParticipantID string `json:"participant_id"`
	Name          string `json:"name"`
	Score         int64  `json:"score"`
	Secondary     int64  `json:"secondary_score"`
	Rank          uint64 `json:"rank"`
	Submissions   uint32 `json:"submissions"`
	Revision      int64  `json:"-"`
}

type Page struct {
	Board   Board   `json:"board"`
	Window  Window  `json:"window"`
	Entries []Entry `json:"entries"`
	Next    string  `json:"next_cursor,omitempty"`
}

type Directory struct {
	Boards []Board `json:"boards"`
	Next   string  `json:"next_key,omitempty"`
}

type scorePosition struct {
	ParticipantID string
	Score         int64
	Secondary     int64
}

type scoreCursor struct {
	BoardID  string         `json:"board"`
	WindowID uint64         `json:"window"`
	Order    scoring.Order  `json:"order"`
	Position *scorePosition `json:"position,omitempty"`
}

func (entry Entry) position() scorePosition {
	return scorePosition{ParticipantID: entry.ParticipantID, Score: entry.Score, Secondary: entry.Secondary}
}

func (s Repository) List(ctx context.Context, after string, limit int) (Directory, error) {
	if after != "" && !keys.Valid(after, 64) || limit < 1 || limit > 100 {
		return Directory{}, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+scoreboardColumns+` FROM scoreboards
		WHERE board_key > $1 ORDER BY board_key LIMIT $2`, after, limit+1)
	if err != nil {
		return Directory{}, err
	}
	defer rows.Close()
	directory := Directory{Boards: make([]Board, 0, limit)}
	for rows.Next() {
		if len(directory.Boards) == limit {
			directory.Next = directory.Boards[limit-1].Key
			break
		}
		board, err := scanScoreboard(rows)
		if err != nil {
			return Directory{}, err
		}
		directory.Boards = append(directory.Boards, board)
	}
	return directory, rows.Err()
}

// Entries lists a board by public key. A nil window selects the current
// window or the one pinned by the cursor. Each page uses a single snapshot.
func (s Repository) Entries(ctx context.Context, key string, windowID *uint64, after string, limit int) (Page, error) {
	if len(after) > 512 || limit < 1 || limit > 100 {
		return Page{}, ErrInvalid
	}
	var cursor scoreCursor
	if after != "" {
		data, err := base64.RawURLEncoding.Strict().DecodeString(after)
		if err != nil || json.Unmarshal(data, &cursor) != nil || !ValidID(cursor.BoardID) ||
			cursor.Order != scoring.Ascending && cursor.Order != scoring.Descending ||
			windowID != nil && *windowID != cursor.WindowID {
			return Page{}, ErrInvalid
		}
		if p := cursor.Position; p != nil && (!keys.Valid(p.ParticipantID, 64) || !scoring.Valid(p.Score) || !scoring.Valid(p.Secondary)) {
			return Page{}, ErrInvalid
		}
		windowID = &cursor.WindowID
	}
	return readScoreboard(ctx, s, key, func(tx *sql.Tx, board Board, clock scoreboardClock) (Page, error) {
		if after != "" && (cursor.BoardID != board.ID || cursor.Order != board.Order) {
			return Page{}, ErrInvalid
		}
		window, err := clock.selectedWindow(windowID)
		if err != nil {
			return Page{}, err
		}
		return readScoreboardPage(ctx, tx, board, window, cursor.Position, limit, 0)
	})
}

// CursorFromRank creates a keyset cursor starting at the positive
// absolute rank. A nil window selects the current window. The cursor pins that
// window even at rank one and remains usable if its predecessor is later removed.
func (s Repository) CursorFromRank(ctx context.Context, key string, windowID *uint64, rank int64) (string, error) {
	if rank < 1 {
		return "", ErrInvalid
	}
	return readScoreboard(ctx, s, key, func(tx *sql.Tx, board Board, clock scoreboardClock) (string, error) {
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

// EntriesFromRank finds and reads an absolute rank in one snapshot.
func (s Repository) EntriesFromRank(ctx context.Context, key string, windowID *uint64, rank int64, limit int) (Page, error) {
	if rank < 1 || limit < 1 || limit > 100 {
		return Page{}, ErrInvalid
	}
	return readScoreboard(ctx, s, key, func(tx *sql.Tx, board Board, clock scoreboardClock) (Page, error) {
		window, err := clock.selectedWindow(windowID)
		if err != nil {
			return Page{}, err
		}
		position, err := scoreboardRankPredecessor(ctx, tx, board, window.ID, rank)
		if err != nil {
			return Page{}, err
		}
		return readScoreboardPage(ctx, tx, board, window, position, limit, rank)
	})
}

func scoreboardRankPredecessor(ctx context.Context, tx *sql.Tx, board Board, windowID uint64, rank int64) (*scorePosition, error) {
	if rank == 1 {
		return nil, nil
	}
	// Both score orders have a partial index on visible entries. The rank
	// seek reads only the ordering tuple. Following pages use strict keysets.
	query := `SELECT e.participant_id, e.published_score, e.published_secondary_score
		FROM scoreboard_entries e WHERE e.board_id = $1 AND e.window_id = $2 AND e.published_active ORDER BY ` +
		scoreOrdering(board.Order, false, "e.published_score", "e.published_secondary_score") + ` LIMIT 1 OFFSET $3`
	var position scorePosition
	err := tx.QueryRowContext(ctx, query, board.ID, windowID, rank-2).Scan(&position.ParticipantID, &position.Score, &position.Secondary)
	if isMissing(err) {
		return nil, ErrNotFound
	}
	return &position, err
}

func encodeScoreCursor(board Board, windowID uint64, position *scorePosition) (string, error) {
	data, err := json.Marshal(scoreCursor{BoardID: board.ID, WindowID: windowID, Order: board.Order, Position: position})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func readScoreboardPage(ctx context.Context, tx *sql.Tx, board Board, window Window,
	position *scorePosition, limit int, knownRank int64,
) (Page, error) {
	entries, err := queryScoreboardEntries(ctx, tx, board, window.ID, position, false, limit+1)
	if err != nil {
		return Page{}, err
	}
	if knownRank > 0 {
		// The predecessor and the page were read under the same snapshot.
		// Ordinary continuation still recomputes ranks after intervening edits.
		rankScoreboardEntries(entries, uint64(knownRank)-1)
	} else if err := setScoreRanks(ctx, tx, board, window.ID, entries, position == nil); err != nil {
		return Page{}, err
	}
	page := Page{Board: board, Window: window, Entries: entries}
	if len(entries) > limit {
		page.Entries = entries[:limit]
		last := entries[limit-1].position()
		page.Next, err = encodeScoreCursor(board, window.ID, &last)
	}
	return page, err
}

// ParticipantEntry reads the public rank and revision of one participant.
func (s Repository) ParticipantEntry(ctx context.Context, key, participant string, windowID *uint64) (Page, error) {
	if !keys.Valid(participant, 64) {
		return Page{}, ErrInvalid
	}
	return readScoreboard(ctx, s, key, func(tx *sql.Tx, board Board, clock scoreboardClock) (Page, error) {
		window, err := clock.selectedWindow(windowID)
		if err != nil {
			return Page{}, err
		}
		page := Page{Board: board, Window: window, Entries: []Entry{}}
		entry, err := scoreboardEntryAt(ctx, tx, board.ID, window.ID, participant)
		if err == ErrNotFound {
			return page, nil
		}
		if err != nil {
			return Page{}, err
		}
		page.Entries = append(page.Entries, entry)
		return page, setScoreRanks(ctx, tx, board, window.ID, page.Entries, false)
	})
}

// Around centers a page on a participant in the given or current window.
func (s Repository) Around(ctx context.Context, key, participant string, windowID *uint64, limit int) (Page, error) {
	if !keys.Valid(participant, 64) || limit < 1 || limit > 100 {
		return Page{}, ErrInvalid
	}
	return readScoreboard(ctx, s, key, func(tx *sql.Tx, board Board, clock scoreboardClock) (Page, error) {
		window, err := clock.selectedWindow(windowID)
		if err != nil {
			return Page{}, err
		}
		at, err := scoreboardEntryAt(ctx, tx, board.ID, window.ID, participant)
		if err != nil {
			return Page{}, err
		}
		position := at.position()
		before, err := queryScoreboardEntries(ctx, tx, board, window.ID, &position, true, limit-1)
		if err != nil {
			return Page{}, err
		}
		after, err := queryScoreboardEntries(ctx, tx, board, window.ID, &position, false, limit-1)
		if err != nil {
			return Page{}, err
		}
		takeBefore := min((limit-1)/2, len(before))
		takeAfter := min(limit-1-takeBefore, len(after))
		takeBefore = min(limit-1-takeAfter, len(before))
		entries := before[:takeBefore]
		slices.Reverse(entries)
		entries = append(entries, at)
		entries = append(entries, after[:takeAfter]...)
		if err := setScoreRanks(ctx, tx, board, window.ID, entries, false); err != nil {
			return Page{}, err
		}
		return Page{Board: board, Window: window, Entries: entries}, nil
	})
}

func readScoreboard[T any](ctx context.Context, s Repository, key string, read func(*sql.Tx, Board, scoreboardClock) (T, error)) (T, error) {
	var zero T
	if !keys.Valid(key, 64) {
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

const scoreboardEntrySource = ` FROM scoreboard_entries e JOIN scoreboard_participant_names p ON p.id = e.participant_id`

const scoreboardEntryQuery = `SELECT e.participant_id, p.name, e.published_score, e.published_secondary_score,
	e.submissions, COALESCE(e.historical_revision, e.revision)` + scoreboardEntrySource

func scoreboardEntryAt(ctx context.Context, tx *sql.Tx, boardID string, windowID uint64, participant string) (Entry, error) {
	return scanScoreboardEntry(tx.QueryRowContext(ctx, scoreboardEntryQuery+
		` WHERE e.board_id = $1 AND e.window_id = $2 AND e.participant_id = $3 AND e.published_active`, boardID, windowID, participant))
}

func queryScoreboardEntries(ctx context.Context, tx *sql.Tx, board Board, windowID uint64, position *scorePosition, before bool, limit int) ([]Entry, error) {
	if limit == 0 {
		return []Entry{}, nil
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

func readScoreboardEntries(ctx context.Context, tx *sql.Tx, limit int, query string, args ...any) ([]Entry, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make([]Entry, 0, limit)
	for rows.Next() {
		entry, err := scanScoreboardEntry(rows)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func scanScoreboardEntry(row rowScanner) (Entry, error) {
	var entry Entry
	err := row.Scan(&entry.ParticipantID, &entry.Name, &entry.Score, &entry.Secondary, &entry.Submissions, &entry.Revision)
	if isMissing(err) {
		return Entry{}, ErrNotFound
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
	return score + " " + scores + ", " + secondary + " " + scores + ", e.participant_id " + id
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
		" $4 OR (e.published_secondary_score = $4 AND e.participant_id " + id + " $5))))"
}

func appendScoreBoundaryArgs(args []any, position scorePosition) []any {
	return append(args, position.Score, position.Secondary, position.ParticipantID)
}

func setScoreRanks(ctx context.Context, tx *sql.Tx, board Board, windowID uint64, entries []Entry, startsAtTop bool) error {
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

func rankScoreboardEntries(entries []Entry, ahead uint64) {
	for i := range entries {
		entries[i].Rank = ahead + uint64(i) + 1
	}
}

// Lookup returns public absolute ranks from the chosen or current window.
func (s Repository) Lookup(ctx context.Context, key string, windowID *uint64, participants []string) (Page, error) {
	if len(participants) < 1 || len(participants) > 64 {
		return Page{}, ErrInvalid
	}
	for _, participant := range participants {
		if !keys.Valid(participant, 64) {
			return Page{}, ErrInvalid
		}
	}
	return readScoreboard(ctx, s, key, func(tx *sql.Tx, board Board, clock scoreboardClock) (Page, error) {
		window, err := clock.selectedWindow(windowID)
		if err != nil {
			return Page{}, err
		}
		rows, err := tx.QueryContext(ctx, `WITH ranked AS (
			SELECT e.participant_id, e.published_score, e.published_secondary_score, e.submissions,
			row_number() OVER (ORDER BY `+scoreOrdering(board.Order, false, "e.published_score", "e.published_secondary_score")+`) AS place
			FROM scoreboard_entries e WHERE e.board_id = $1 AND e.window_id = $2 AND e.published_active
		) SELECT ranked.participant_id, p.name, ranked.published_score, ranked.published_secondary_score, ranked.submissions, ranked.place
		FROM ranked JOIN scoreboard_participant_names p ON p.id = ranked.participant_id
		WHERE ranked.participant_id = ANY($3::varchar[]) ORDER BY ranked.place`, board.ID, window.ID, participants)
		if err != nil {
			return Page{}, err
		}
		defer rows.Close()
		page := Page{Board: board, Window: window, Entries: make([]Entry, 0, len(participants))}
		for rows.Next() {
			var entry Entry
			if err := rows.Scan(&entry.ParticipantID, &entry.Name, &entry.Score, &entry.Secondary, &entry.Submissions, &entry.Rank); err != nil {
				return Page{}, err
			}
			page.Entries = append(page.Entries, entry)
		}
		return page, rows.Err()
	})
}
