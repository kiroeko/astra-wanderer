package scoreboards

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
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/schedule"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
)

type Definition struct {
	Key                string        `json:"key"`
	Name               string        `json:"name"`
	Order              scoring.Order `json:"order"`
	Rule               scoring.Rule  `json:"rule"`
	ResetSeconds       uint32        `json:"reset_seconds"`
	ResetOffsetSeconds uint32        `json:"reset_offset_seconds"`
	ResetCron          string        `json:"reset_cron"`
	MaxSubmissions     uint32        `json:"max_submissions"`
}

type Board struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	Definition
}

type Submission struct {
	ParticipantID string `json:"participant_id"`
	Score         int64  `json:"score"`
	Secondary     int64  `json:"secondary_score"`
	Applied       bool   `json:"applied"`
	WindowID      uint64 `json:"window_id"`
	Submissions   uint32 `json:"submissions"`
}

// Stable errors so authorities can distinguish a missed reset from a quota
// rejection. Both remain conflicts for callers using the generic errors.
var (
	ErrWindowChanged = fmt.Errorf("%w: scoreboard window is no longer current", ErrConflict)
	ErrQuotaExceeded = fmt.Errorf("%w: scoreboard submission quota reached", ErrConflict)
)

const scoreboardColumns = "id, board_key, name, sort_order, score_rule, reset_seconds, reset_offset_seconds, reset_cron, max_submissions, created_at"

func scanScoreboard(row rowScanner) (Board, error) {
	var board Board
	err := row.Scan(&board.ID, &board.Key, &board.Name, &board.Order, &board.Rule,
		&board.ResetSeconds, &board.ResetOffsetSeconds, &board.ResetCron, &board.MaxSubmissions, &board.CreatedAt)
	if isMissing(err) {
		return Board{}, ErrNotFound
	}
	return board, err
}

// Create registers a standalone authority-only board. Recreating the
// same key with the same definition returns its current instance.
func (s Repository) Create(ctx context.Context, definition Definition) (Board, error) {
	return inTx(ctx, s, func(tx *sql.Tx) (Board, error) { return CreateTx(ctx, tx, definition) })
}

// CreateTx registers the same board definition alongside a host's setup writes.
func CreateTx(ctx context.Context, tx *sql.Tx, definition Definition) (Board, error) {
	definition, err := NormalizeDefinition(definition)
	if err != nil {
		return Board{}, err
	}
	return createScoreboard(ctx, tx, definition, true)
}

func NormalizeDefinition(definition Definition) (Definition, error) {
	definition.Name = strings.TrimSpace(definition.Name)
	var err error
	definition.Order, definition.Rule, err = scoring.Normalize(definition.Order, definition.Rule)
	if err != nil {
		return Definition{}, scoreError(err)
	}
	if !keys.Valid(definition.Key, 64) || definition.Name == "" || !utf8.ValidString(definition.Name) ||
		utf8.RuneCountInString(definition.Name) > 32 || strings.ContainsAny(definition.Name, "\x00\r\n\t") ||
		definition.ResetOffsetSeconds != 0 && definition.ResetOffsetSeconds >= definition.ResetSeconds {
		return Definition{}, ErrInvalid
	}
	cron, err := schedule.NormalizeCron(definition.ResetCron)
	if err != nil || cron != "" && definition.ResetSeconds != 0 {
		return Definition{}, ErrInvalid
	}
	definition.ResetCron = cron

	return definition, nil
}

// CreateUniqueTx publishes a new board. The caller
// uses its transaction to record the corresponding permissioned change.
func CreateUniqueTx(ctx context.Context, tx *sql.Tx, definition Definition) (Board, error) {
	definition, err := NormalizeDefinition(definition)
	if err != nil {
		return Board{}, err
	}
	return createScoreboard(ctx, tx, definition, false)
}

func createScoreboard(ctx context.Context, tx *sql.Tx, definition Definition, allowExisting bool) (Board, error) {
	id := rand.Text()
	if _, err := tx.ExecContext(ctx, `INSERT INTO scoreboards
			(id, board_key, name, sort_order, score_rule, reset_seconds, reset_offset_seconds, reset_cron, max_submissions, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, statement_timestamp())
			ON CONFLICT (board_key) DO UPDATE SET board_key = EXCLUDED.board_key`,
		id, definition.Key, definition.Name, definition.Order, definition.Rule, definition.ResetSeconds,
		definition.ResetOffsetSeconds, definition.ResetCron, definition.MaxSubmissions); err != nil {
		return Board{}, err
	}
	board, err := scoreboardByKey(ctx, tx, definition.Key)
	if err == nil && (board.Definition != definition || !allowExisting && board.ID != id) {
		return Board{}, ErrConflict
	}
	if err == nil && board.ResetCron != "" {
		if _, err := schedule.NextCron(board.ResetCron, board.CreatedAt); err != nil {
			return Board{}, fmt.Errorf("%w: calendar schedule has no next reset: %v", ErrInvalid, err)
		}
	}
	return board, err
}

func scoreboardByKey(ctx context.Context, query rowQuery, key string) (Board, error) {
	return scanScoreboard(query.QueryRowContext(ctx, `SELECT `+scoreboardColumns+` FROM scoreboards WHERE board_key = $1`, key))
}

func ValidID(id string) bool { return len(id) == 26 && keys.Valid(id, 26) }

func lockScoreboard(ctx context.Context, tx *sql.Tx, id string) (Board, error) {
	return scanScoreboard(tx.QueryRowContext(ctx, `SELECT `+scoreboardColumns+`
		FROM scoreboards WHERE id = $1 FOR SHARE`, id))
}

// LockSubmissionBoardTx starts the lock order for a cross-domain write.
// Take the application's account and asset locks after this board lock and
// before SubmitInWindowTx locks the participant.
func LockSubmissionBoardTx(ctx context.Context, tx *sql.Tx, id string) error {
	if !ValidID(id) {
		return ErrInvalid
	}
	_, err := lockScoreboard(ctx, tx, id)
	return err
}

func lockScoreboardParticipant(ctx context.Context, tx *sql.Tx, board Board, participant string, windowID uint64) error {
	if err := lockParticipant(ctx, tx, participant); err != nil {
		return err
	}
	return checkCurrentWindow(ctx, tx, board, windowID)
}

func checkCurrentWindow(ctx context.Context, tx *sql.Tx, board Board, windowID uint64) error {
	// Sample PostgreSQL after the lock wait. A queued request cannot cross into
	// the next window, and the shared board lock fences the reset dispatcher.
	clock, err := readScoreboardClock(ctx, tx, board)
	if err != nil {
		return err
	}
	if windowID != clock.current {
		return ErrWindowChanged
	}
	return nil
}

// Delete retires a particular board instance and its entries.
// An old instance ID cannot delete or write a board recreated with its name.
func (s Repository) Delete(ctx context.Context, id string) error {
	if !ValidID(id) {
		return ErrInvalid
	}
	_, err := s.db.ExecContext(ctx, "DELETE FROM scoreboards WHERE id = $1", id)
	return err
}

// Submit changes a participant's score on a perpetual board.
func (s Repository) Submit(ctx context.Context, boardID, participant, key string, score, secondary int64) (Submission, error) {
	return s.SubmitInWindow(ctx, boardID, participant, key, 0, score, secondary)
}

// SubmitInWindow fences a submission to the current window (zero on a
// perpetual board). The request key stays reserved across windows, so retries
// return the original result even after reset.
func (s Repository) SubmitInWindow(ctx context.Context, boardID, participant, key string, windowID uint64, score, secondary int64) (Submission, error) {
	return inTx(ctx, s, func(tx *sql.Tx) (Submission, error) {
		return SubmitInWindowTx(ctx, tx, boardID, participant, key, windowID, score, secondary)
	})
}

// SubmitInWindowTx applies an authorized score and stores its receipt in the
// caller's transaction. It locks the board and participant, then claims the
// request key. Use LockSubmissionBoardTx first when combining asset writes.
func SubmitInWindowTx(ctx context.Context, tx *sql.Tx, boardID, participant, key string, windowID uint64, score, secondary int64) (Submission, error) {
	if !scoring.Valid(score) || !scoring.Valid(secondary) {
		return Submission{}, ErrInvalid
	}
	result, err := applyScoreMutationTx(ctx, tx, boardID, key, scoreMutation{
		ParticipantID: participant, Score: score, Secondary: secondary, WindowID: windowID,
	})
	if err != nil {
		return Submission{}, err
	}
	if result.Submission == nil {
		return Submission{}, errors.New("missing scoreboard submission receipt")
	}
	return *result.Submission, nil
}

// DeleteEntry removes a participant's entry from a perpetual board.
func (s Repository) DeleteEntry(ctx context.Context, boardID, participant, key string) (bool, error) {
	return s.DeleteEntryInWindow(ctx, boardID, participant, key, 0)
}

// DeleteEntryInWindow hides the entry in the current window. Its attempts
// remain counted toward the quota, and a retry cannot hide a later entry.
func (s Repository) DeleteEntryInWindow(ctx context.Context, boardID, participant, key string, windowID uint64) (bool, error) {
	return inTx(ctx, s, func(tx *sql.Tx) (bool, error) {
		result, err := applyScoreMutationTx(ctx, tx, boardID, key, scoreMutation{ParticipantID: participant, WindowID: windowID, Remove: true})
		return result.Removed, err
	})
}

type scoreMutation struct {
	ParticipantID string
	Score         int64
	Secondary     int64
	WindowID      uint64
	Remove        bool
}

type scoreMutationReceipt struct {
	FormatVersion uint32      `json:"format_version"`
	Submission    *Submission `json:"submission,omitempty"`
	Removed       bool        `json:"removed,omitempty"`
}

func applyScoreMutationTx(ctx context.Context, tx *sql.Tx, boardID, key string, mutation scoreMutation) (scoreMutationReceipt, error) {
	if !ValidID(boardID) || !keys.Valid(key, 96) || !keys.Valid(mutation.ParticipantID, 64) {
		return scoreMutationReceipt{}, ErrInvalid
	}
	data, err := json.Marshal(mutation)
	if err != nil {
		return scoreMutationReceipt{}, err
	}
	digest := sha256.Sum256(data)
	// Prevent deletion or replacement of the board while its score and
	// idempotency receipt are changed.
	board, err := lockScoreboard(ctx, tx, boardID)
	if err != nil {
		return scoreMutationReceipt{}, err
	}
	// Participant deletion takes this row before cascading into its receipts.
	if err := lockParticipant(ctx, tx, mutation.ParticipantID); err != nil {
		return scoreMutationReceipt{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO scoreboard_requests (board_id, request_key, payload_hash, participant_id)
		VALUES ($1, $2, $3, $4) ON CONFLICT (board_id, request_key) DO NOTHING`, boardID, key, digest[:], mutation.ParticipantID); err != nil {
		return scoreMutationReceipt{}, err
	}
	var previous, response []byte
	var subject sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT payload_hash, response_data, participant_id FROM scoreboard_requests
		WHERE board_id = $1 AND request_key = $2`, boardID, key).Scan(&previous, &response, &subject); err != nil {
		return scoreMutationReceipt{}, err
	}
	if !bytes.Equal(previous, digest[:]) {
		return scoreMutationReceipt{}, ErrConflict
	}
	if !subject.Valid {
		return scoreMutationReceipt{}, ErrNotFound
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
	if err := checkCurrentWindow(ctx, tx, board, mutation.WindowID); err != nil {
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
}

func changeScore(ctx context.Context, tx *sql.Tx, board Board, mutation scoreMutation) (scoreMutationReceipt, error) {
	receipt := scoreMutationReceipt{FormatVersion: 1}
	if mutation.Remove {
		result, err := tx.ExecContext(ctx, `UPDATE scoreboard_entries SET active = FALSE, revision = revision + 1
			WHERE board_id = $1 AND window_id = $2 AND participant_id = $3 AND active = TRUE`,
			board.ID, mutation.WindowID, mutation.ParticipantID)
		if err != nil {
			return scoreMutationReceipt{}, err
		}
		count, err := result.RowsAffected()
		receipt.Removed = count == 1
		return receipt, err
	}
	previous := Submission{ParticipantID: mutation.ParticipantID}
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT score, secondary_score, submissions, active FROM scoreboard_entries
		WHERE board_id = $1 AND window_id = $2 AND participant_id = $3`,
		board.ID, mutation.WindowID, mutation.ParticipantID).Scan(&previous.Score, &previous.Secondary, &previous.Submissions, &active)
	if err != nil && !isMissing(err) {
		return scoreMutationReceipt{}, err
	}
	if !active {
		previous.Score, previous.Secondary = 0, 0
	}
	value, applied, err := scoring.Apply(board.Order, board.Rule,
		scoring.Value{Score: previous.Score, Secondary: previous.Secondary},
		scoring.Value{Score: mutation.Score, Secondary: mutation.Secondary}, active)
	if err != nil {
		return scoreMutationReceipt{}, scoreError(err)
	}
	if previous.Submissions == ^uint32(0) || board.MaxSubmissions != 0 && previous.Submissions >= board.MaxSubmissions {
		return scoreMutationReceipt{}, ErrQuotaExceeded
	}
	current := Submission{ParticipantID: mutation.ParticipantID, Score: value.Score, Secondary: value.Secondary, Applied: applied,
		WindowID: mutation.WindowID, Submissions: previous.Submissions + 1}
	if _, err := tx.ExecContext(ctx, `INSERT INTO scoreboard_entries
		(board_id, window_id, participant_id, score, secondary_score, submissions) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (board_id, window_id, participant_id) DO UPDATE
		SET score = EXCLUDED.score, secondary_score = EXCLUDED.secondary_score, submissions = EXCLUDED.submissions,
			active = TRUE, revision = scoreboard_entries.revision + 1`,
		board.ID, mutation.WindowID, current.ParticipantID, current.Score, current.Secondary, current.Submissions); err != nil {
		return scoreMutationReceipt{}, err
	}
	receipt.Submission = &current
	return receipt, nil
}
