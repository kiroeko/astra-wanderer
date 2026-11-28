package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type ScoreboardOrder string

const (
	ScoreAscending  ScoreboardOrder = "ascending"
	ScoreDescending ScoreboardOrder = "descending"
)

type ScoreboardRule string

const (
	ScoreReplace   ScoreboardRule = "replace"
	ScoreBest      ScoreboardRule = "best"
	ScoreIncrement ScoreboardRule = "increment"
	ScoreDecrement ScoreboardRule = "decrement"
)

// Both score fields stay exact for JSON consumers using either int64 or a
// JavaScript number. The signed range allows penalties and low-is-better games.
const maxScore = 1<<53 - 1

type ScoreboardDefinition struct {
	Key                string          `json:"key"`
	Name               string          `json:"name"`
	Order              ScoreboardOrder `json:"order"`
	Rule               ScoreboardRule  `json:"rule"`
	ResetSeconds       uint32          `json:"reset_seconds"`
	ResetOffsetSeconds uint32          `json:"reset_offset_seconds"`
	ResetCron          string          `json:"reset_cron"`
	MaxSubmissions     uint32          `json:"max_submissions"`
}

type Scoreboard struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	ScoreboardDefinition
}

type ScoreSubmission struct {
	Character   string `json:"character_id"`
	Score       int64  `json:"score"`
	Secondary   int64  `json:"secondary_score"`
	Applied     bool   `json:"applied"`
	WindowID    uint64 `json:"window_id"`
	Submissions uint32 `json:"submissions"`
}

// Stable errors so authorities can distinguish a missed reset from a quota
// rejection. Both remain conflicts for callers using the generic errors.
var (
	ErrScoreWindowChanged = fmt.Errorf("%w: scoreboard window is no longer current", ErrConflict)
	ErrScoreQuotaExceeded = fmt.Errorf("%w: scoreboard submission quota reached", ErrConflict)
)

const scoreboardColumns = "id, board_key, name, sort_order, score_rule, reset_seconds, reset_offset_seconds, reset_cron, max_submissions, created_at"

func scanScoreboard(row rowScanner) (Scoreboard, error) {
	var board Scoreboard
	err := row.Scan(&board.ID, &board.Key, &board.Name, &board.Order, &board.Rule,
		&board.ResetSeconds, &board.ResetOffsetSeconds, &board.ResetCron, &board.MaxSubmissions, &board.CreatedAt)
	if IsMissing(err) {
		return Scoreboard{}, ErrNotFound
	}
	return board, err
}

// CreateScoreboard registers a standalone authority-only board. Recreating the
// same key with the same definition returns its current instance.
func (s *Store) CreateScoreboard(ctx context.Context, definition ScoreboardDefinition) (Scoreboard, error) {
	definition, err := normalizeScoreboardDefinition(definition)
	if err != nil {
		return Scoreboard{}, err
	}
	return InTx(ctx, s, func(tx *sql.Tx) (Scoreboard, error) {
		return createScoreboard(ctx, tx, definition, true)
	})
}

func normalizeScoreboardDefinition(definition ScoreboardDefinition) (ScoreboardDefinition, error) {
	definition.Name = strings.TrimSpace(definition.Name)
	if definition.Order == "" {
		definition.Order = ScoreDescending
	}
	if definition.Rule == "" {
		definition.Rule = ScoreBest
	}
	if !ValidKey(definition.Key, 64) || !validName(definition.Name) ||
		definition.Order != ScoreAscending && definition.Order != ScoreDescending ||
		definition.ResetOffsetSeconds != 0 && definition.ResetOffsetSeconds >= definition.ResetSeconds {
		return ScoreboardDefinition{}, ErrInvalid
	}
	cron, err := normalizeScoreboardCron(definition.ResetCron)
	if err != nil || cron != "" && definition.ResetSeconds != 0 {
		return ScoreboardDefinition{}, ErrInvalid
	}
	definition.ResetCron = cron
	switch definition.Rule {
	case ScoreBest, ScoreReplace, ScoreIncrement, ScoreDecrement:
	default:
		return ScoreboardDefinition{}, ErrInvalid
	}
	return definition, nil
}

func createScoreboard(ctx context.Context, tx *sql.Tx, definition ScoreboardDefinition, allowExisting bool) (Scoreboard, error) {
	id := rand.Text()
	if _, err := tx.ExecContext(ctx, `INSERT INTO scoreboards
			(id, board_key, name, sort_order, score_rule, reset_seconds, reset_offset_seconds, reset_cron, max_submissions, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, statement_timestamp())
			ON CONFLICT (board_key) DO UPDATE SET board_key = EXCLUDED.board_key`,
		id, definition.Key, definition.Name, definition.Order, definition.Rule, definition.ResetSeconds,
		definition.ResetOffsetSeconds, definition.ResetCron, definition.MaxSubmissions); err != nil {
		return Scoreboard{}, err
	}
	board, err := scoreboardByKey(ctx, tx, definition.Key)
	if err == nil && (board.ScoreboardDefinition != definition || !allowExisting && board.ID != id) {
		return Scoreboard{}, ErrConflict
	}
	if err == nil && board.ResetCron != "" {
		if _, err := nextCalendarBoundary(board.ResetCron, board.CreatedAt); err != nil {
			return Scoreboard{}, fmt.Errorf("%w: calendar schedule has no next reset: %v", ErrInvalid, err)
		}
	}
	return board, err
}

func scoreboardByKey(ctx context.Context, query rowQuery, key string) (Scoreboard, error) {
	return scanScoreboard(query.QueryRowContext(ctx, `SELECT `+scoreboardColumns+` FROM scoreboards WHERE board_key = $1`, key))
}

func validScoreboardID(id string) bool { return len(id) == 26 && ValidKey(id, 26) }

func lockScoreboard(ctx context.Context, tx *sql.Tx, id string) (Scoreboard, error) {
	return scanScoreboard(tx.QueryRowContext(ctx, `SELECT `+scoreboardColumns+`
		FROM scoreboards WHERE id = $1 FOR SHARE`, id))
}

func lockScoreboardCharacter(ctx context.Context, tx *sql.Tx, board Scoreboard, character string, windowID uint64) error {
	// The character lock also serializes submissions before the entry first exists.
	if err := lockCharacters(ctx, tx, []string{character}); err != nil {
		return err
	}
	// Sample PostgreSQL after the lock wait. A queued request cannot cross into
	// the next window, and the shared board lock fences the reset dispatcher.
	clock, err := readScoreboardClock(ctx, tx, board)
	if err != nil {
		return err
	}
	if windowID != clock.current {
		return ErrScoreWindowChanged
	}
	return nil
}

// DeleteScoreboard retires a particular board instance and its entries.
// An old instance ID cannot delete or write a board recreated with its name.
func (s *Store) DeleteScoreboard(ctx context.Context, id string) error {
	if !validScoreboardID(id) {
		return ErrInvalid
	}
	_, err := s.db.ExecContext(ctx, "DELETE FROM scoreboards WHERE id = $1", id)
	return err
}

// SubmitScore changes a character's score on a perpetual board.
func (s *Store) SubmitScore(ctx context.Context, boardID, character, key string, score, secondary int64) (ScoreSubmission, error) {
	return s.SubmitScoreInWindow(ctx, boardID, character, key, 0, score, secondary)
}

// SubmitScoreInWindow fences a submission to the current window (zero on a
// perpetual board). The request key stays reserved across windows, so retries
// return the original result even after reset.
func (s *Store) SubmitScoreInWindow(ctx context.Context, boardID, character, key string, windowID uint64, score, secondary int64) (ScoreSubmission, error) {
	if !validScore(score) || !validScore(secondary) {
		return ScoreSubmission{}, ErrInvalid
	}
	result, err := s.applyScoreMutation(ctx, boardID, key, scoreMutation{
		Character: character, Score: score, Secondary: secondary, WindowID: windowID,
	})
	if err != nil {
		return ScoreSubmission{}, err
	}
	if result.Submission == nil {
		return ScoreSubmission{}, errors.New("missing scoreboard submission receipt")
	}
	return *result.Submission, nil
}

// DeleteScore removes a character's entry from a perpetual board.
func (s *Store) DeleteScore(ctx context.Context, boardID, character, key string) (bool, error) {
	return s.DeleteScoreInWindow(ctx, boardID, character, key, 0)
}

// DeleteScoreInWindow hides the entry in the current window. Its attempts
// remain counted toward the quota, and a retry cannot hide a later entry.
func (s *Store) DeleteScoreInWindow(ctx context.Context, boardID, character, key string, windowID uint64) (bool, error) {
	result, err := s.applyScoreMutation(ctx, boardID, key, scoreMutation{Character: character, WindowID: windowID, Remove: true})
	return result.Removed, err
}

type scoreMutation struct {
	Character string
	Score     int64
	Secondary int64
	WindowID  uint64
	Remove    bool
}

type scoreMutationReceipt struct {
	FormatVersion uint32           `json:"format_version"`
	Submission    *ScoreSubmission `json:"submission,omitempty"`
	Removed       bool             `json:"removed,omitempty"`
}

func (s *Store) applyScoreMutation(ctx context.Context, boardID, key string, mutation scoreMutation) (scoreMutationReceipt, error) {
	if !validScoreboardID(boardID) || !ValidKey(key, 96) || !ValidKey(mutation.Character, 64) {
		return scoreMutationReceipt{}, ErrInvalid
	}
	data, err := json.Marshal(mutation)
	if err != nil {
		return scoreMutationReceipt{}, err
	}
	digest := sha256.Sum256(data)
	return InTx(ctx, s, func(tx *sql.Tx) (scoreMutationReceipt, error) {
		// Prevent deletion or replacement of the board while its score and
		// idempotency receipt are changed.
		board, err := lockScoreboard(ctx, tx, boardID)
		if err != nil {
			return scoreMutationReceipt{}, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO scoreboard_requests (board_id, request_key, payload_hash)
			VALUES ($1, $2, $3) ON CONFLICT (board_id, request_key) DO NOTHING`, boardID, key, digest[:]); err != nil {
			return scoreMutationReceipt{}, err
		}
		var previous, response []byte
		if err := tx.QueryRowContext(ctx, `SELECT payload_hash, response_data FROM scoreboard_requests
			WHERE board_id = $1 AND request_key = $2`, boardID, key).Scan(&previous, &response); err != nil {
			return scoreMutationReceipt{}, err
		}
		if !bytes.Equal(previous, digest[:]) {
			return scoreMutationReceipt{}, ErrConflict
		}
		if response != nil {
			var receipt scoreMutationReceipt
			if err := json.Unmarshal(response, &receipt); err != nil {
				return scoreMutationReceipt{}, err
			}
			if receipt.FormatVersion != 1 {
				return scoreMutationReceipt{}, errors.New("unsupported scoreboard receipt format")
			}
			return receipt, nil
		}
		if err := lockScoreboardCharacter(ctx, tx, board, mutation.Character, mutation.WindowID); err != nil {
			return scoreMutationReceipt{}, err
		}
		receipt, err := changeScore(ctx, tx, board, mutation)
		if err != nil {
			return scoreMutationReceipt{}, err
		}
		payload, err := json.Marshal(receipt)
		if err != nil {
			return scoreMutationReceipt{}, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE scoreboard_requests SET response_data = $1 WHERE board_id = $2 AND request_key = $3`,
			payload, boardID, key)
		return receipt, err
	})
}

func changeScore(ctx context.Context, tx *sql.Tx, board Scoreboard, mutation scoreMutation) (scoreMutationReceipt, error) {
	receipt := scoreMutationReceipt{FormatVersion: 1}
	if mutation.Remove {
		result, err := tx.ExecContext(ctx, `UPDATE scoreboard_entries SET active = FALSE, revision = revision + 1
			WHERE board_id = $1 AND window_id = $2 AND character_id = $3 AND active = TRUE`,
			board.ID, mutation.WindowID, mutation.Character)
		if err != nil {
			return scoreMutationReceipt{}, err
		}
		count, err := result.RowsAffected()
		receipt.Removed = count == 1
		return receipt, err
	}
	previous := ScoreSubmission{Character: mutation.Character}
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT score, secondary_score, submissions, active FROM scoreboard_entries
		WHERE board_id = $1 AND window_id = $2 AND character_id = $3`,
		board.ID, mutation.WindowID, mutation.Character).Scan(&previous.Score, &previous.Secondary, &previous.Submissions, &active)
	if err != nil && !IsMissing(err) {
		return scoreMutationReceipt{}, err
	}
	if !active {
		previous.Score, previous.Secondary = 0, 0
	}
	current, err := nextScore(board, previous, mutation, active)
	if err != nil {
		return scoreMutationReceipt{}, err
	}
	if previous.Submissions == ^uint32(0) || board.MaxSubmissions != 0 && previous.Submissions >= board.MaxSubmissions {
		return scoreMutationReceipt{}, ErrScoreQuotaExceeded
	}
	current.WindowID, current.Submissions = mutation.WindowID, previous.Submissions+1
	if _, err := tx.ExecContext(ctx, `INSERT INTO scoreboard_entries
		(board_id, window_id, character_id, score, secondary_score, submissions) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (board_id, window_id, character_id) DO UPDATE
		SET score = EXCLUDED.score, secondary_score = EXCLUDED.secondary_score, submissions = EXCLUDED.submissions,
			active = TRUE, revision = scoreboard_entries.revision + 1`,
		board.ID, mutation.WindowID, current.Character, current.Score, current.Secondary, current.Submissions); err != nil {
		return scoreMutationReceipt{}, err
	}
	receipt.Submission = &current
	return receipt, nil
}

func validScore(score int64) bool { return score >= -maxScore && score <= maxScore }

func nextScore(board Scoreboard, previous ScoreSubmission, mutation scoreMutation, exists bool) (ScoreSubmission, error) {
	score, secondary := mutation.Score, mutation.Secondary
	switch board.Rule {
	case ScoreBest:
		if exists {
			better := score > previous.Score || score == previous.Score && secondary > previous.Secondary
			if board.Order == ScoreAscending {
				better = score < previous.Score || score == previous.Score && secondary < previous.Secondary
			}
			if !better {
				return previous, nil
			}
		}
	case ScoreIncrement, ScoreDecrement:
		if score < 0 || secondary < 0 {
			return ScoreSubmission{}, ErrInvalid
		}
		if board.Rule == ScoreDecrement {
			score, secondary = -score, -secondary
		}
		score, secondary = previous.Score+score, previous.Secondary+secondary
		if !validScore(score) || !validScore(secondary) {
			return ScoreSubmission{}, ErrConflict
		}
	}
	return ScoreSubmission{Character: mutation.Character, Score: score, Secondary: secondary,
		Applied: !exists || score != previous.Score || secondary != previous.Secondary}, nil
}
