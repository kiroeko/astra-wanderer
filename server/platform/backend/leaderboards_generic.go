package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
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
	Key   string          `json:"key"`
	Name  string          `json:"name"`
	Order ScoreboardOrder `json:"order"`
	Rule  ScoreboardRule  `json:"rule"`
}

type Scoreboard struct {
	ID string `json:"id"`
	ScoreboardDefinition
}

type ScoreSubmission struct {
	Character string `json:"character_id"`
	Score     int64  `json:"score"`
	Secondary int64  `json:"secondary_score"`
	Applied   bool   `json:"applied"`
}

const scoreboardColumns = "id, board_key, name, sort_order, score_rule"

func scanScoreboard(row rowScanner) (Scoreboard, error) {
	var board Scoreboard
	err := row.Scan(&board.ID, &board.Key, &board.Name, &board.Order, &board.Rule)
	if IsMissing(err) {
		return Scoreboard{}, ErrNotFound
	}
	return board, err
}

// CreateScoreboard registers a standalone authority-only board. Recreating the
// same key with the same definition returns its current instance.
func (s *Store) CreateScoreboard(ctx context.Context, definition ScoreboardDefinition) (Scoreboard, error) {
	definition.Name = strings.TrimSpace(definition.Name)
	if definition.Order == "" {
		definition.Order = ScoreDescending
	}
	if definition.Rule == "" {
		definition.Rule = ScoreBest
	}
	if !ValidKey(definition.Key, 64) || !validName(definition.Name) ||
		definition.Order != ScoreAscending && definition.Order != ScoreDescending {
		return Scoreboard{}, ErrInvalid
	}
	switch definition.Rule {
	case ScoreBest, ScoreReplace, ScoreIncrement, ScoreDecrement:
	default:
		return Scoreboard{}, ErrInvalid
	}
	return InTx(ctx, s, func(tx *sql.Tx) (Scoreboard, error) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO scoreboards (id, board_key, name, sort_order, score_rule)
			VALUES (?, ?, ?, ?, ?) ON DUPLICATE KEY UPDATE board_key = board_key`,
			rand.Text(), definition.Key, definition.Name, definition.Order, definition.Rule); err != nil {
			return Scoreboard{}, err
		}
		board, err := scoreboardByKey(ctx, tx, definition.Key)
		if err == nil && board.ScoreboardDefinition != definition {
			return Scoreboard{}, ErrConflict
		}
		return board, err
	})
}

func scoreboardByKey(ctx context.Context, query rowQuery, key string) (Scoreboard, error) {
	return scanScoreboard(query.QueryRowContext(ctx, `SELECT `+scoreboardColumns+` FROM scoreboards WHERE board_key = ?`, key))
}

func validScoreboardID(id string) bool { return len(id) == 26 && ValidKey(id, 26) }

// DeleteScoreboard retires a particular board instance and its entries.
// An old instance ID cannot delete or write a board recreated with its name.
func (s *Store) DeleteScoreboard(ctx context.Context, id string) error {
	if !validScoreboardID(id) {
		return ErrInvalid
	}
	_, err := s.db.ExecContext(ctx, "DELETE FROM scoreboards WHERE id = ?", id)
	return err
}

// SubmitScore changes a character's score using the board's configured rule.
// key identifies this attempt within the board instance. The same key and
// payload return the original result. Keys must be distinct across attempts.
func (s *Store) SubmitScore(ctx context.Context, boardID, character, key string, score, secondary int64) (ScoreSubmission, error) {
	if !validScore(score) || !validScore(secondary) {
		return ScoreSubmission{}, ErrInvalid
	}
	result, err := s.applyScoreMutation(ctx, boardID, key, scoreMutation{Character: character, Score: score, Secondary: secondary})
	if err != nil {
		return ScoreSubmission{}, err
	}
	if result.Submission == nil {
		return ScoreSubmission{}, errors.New("missing scoreboard submission receipt")
	}
	return *result.Submission, nil
}

// DeleteScore removes a character's entry through the trusted authority API.
// Retrying the same key cannot delete an entry submitted after that removal.
func (s *Store) DeleteScore(ctx context.Context, boardID, character, key string) (bool, error) {
	result, err := s.applyScoreMutation(ctx, boardID, key, scoreMutation{Character: character, Remove: true})
	return result.Removed, err
}

type scoreMutation struct {
	Character string
	Score     int64
	Secondary int64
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
		board, err := scanScoreboard(tx.QueryRowContext(ctx, `SELECT `+scoreboardColumns+`
			FROM scoreboards WHERE id = ? FOR SHARE`, boardID))
		if err != nil {
			return scoreMutationReceipt{}, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO scoreboard_requests (board_id, request_key, payload_hash)
			VALUES (?, ?, ?) ON DUPLICATE KEY UPDATE request_key = request_key`, boardID, key, digest[:]); err != nil {
			return scoreMutationReceipt{}, err
		}
		var previous, response []byte
		if err := tx.QueryRowContext(ctx, `SELECT payload_hash, response_data FROM scoreboard_requests
			WHERE board_id = ? AND request_key = ?`, boardID, key).Scan(&previous, &response); err != nil {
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
		// The character row serializes concurrent score creation even when
		// there is no entry row yet.
		if err := lockCharacters(ctx, tx, []string{mutation.Character}); err != nil {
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
		_, err = tx.ExecContext(ctx, `UPDATE scoreboard_requests SET response_data = ? WHERE board_id = ? AND request_key = ?`,
			payload, boardID, key)
		return receipt, err
	})
}

func changeScore(ctx context.Context, tx *sql.Tx, board Scoreboard, mutation scoreMutation) (scoreMutationReceipt, error) {
	receipt := scoreMutationReceipt{FormatVersion: 1}
	if mutation.Remove {
		result, err := tx.ExecContext(ctx, "DELETE FROM scoreboard_entries WHERE board_id = ? AND character_id = ?",
			board.ID, mutation.Character)
		if err != nil {
			return scoreMutationReceipt{}, err
		}
		count, err := result.RowsAffected()
		receipt.Removed = count == 1
		return receipt, err
	}
	previous := ScoreSubmission{Character: mutation.Character}
	err := tx.QueryRowContext(ctx, `SELECT score, secondary_score FROM scoreboard_entries WHERE board_id = ? AND character_id = ?`,
		board.ID, mutation.Character).Scan(&previous.Score, &previous.Secondary)
	if err != nil && !IsMissing(err) {
		return scoreMutationReceipt{}, err
	}
	exists := err == nil
	current, err := nextScore(board, previous, mutation, exists)
	if err != nil {
		return scoreMutationReceipt{}, err
	}
	if current.Applied {
		if _, err := tx.ExecContext(ctx, `INSERT INTO scoreboard_entries (board_id, character_id, score, secondary_score)
			VALUES (?, ?, ?, ?) ON DUPLICATE KEY UPDATE score = ?, secondary_score = ?`,
			board.ID, current.Character, current.Score, current.Secondary, current.Score, current.Secondary); err != nil {
			return scoreMutationReceipt{}, err
		}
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
