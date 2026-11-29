package scoreboards

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
)

// EntryRevision changes an existing public score with a revision fence.
// A nil Score hides the entry. Historical changes affect published ranks only.
type EntryRevision struct {
	ParticipantID string
	WindowID      uint64
	Revision      int64
	Historical    bool
	Score         *scoring.Value
}

// ReviseEntryTx applies an authorized operator correction in the audit transaction.
func ReviseEntryTx(ctx context.Context, tx *sql.Tx, id string, change EntryRevision) error {
	if !ValidID(id) || !keys.Valid(change.ParticipantID, 64) || change.Revision < 1 ||
		change.Score != nil && (!scoring.Valid(change.Score.Score) || !scoring.Valid(change.Score.Secondary)) {
		return ErrInvalid
	}
	participant, revision := change.ParticipantID, change.Revision
	board, err := lockScoreboard(ctx, tx, id)
	if err != nil {
		return err
	}
	if change.Historical {
		// Take the same locks as current score writers. The reset dispatcher
		// uses the exclusive board lock and always sees original scores.
		if err := lockParticipant(ctx, tx, participant); err != nil {
			return err
		}
		clock, err := readScoreboardClock(ctx, tx, board)
		if err != nil {
			return err
		}
		window, err := clock.window(change.WindowID)
		if err != nil {
			return err
		}
		if !window.Closed {
			return ErrWindowChanged
		}
		const matches = ` WHERE board_id = $1 AND window_id = $2 AND participant_id = $3
					AND COALESCE(historical_revision, revision) = $4 AND published_active`
		if change.Score == nil {
			return requireChanged(tx.ExecContext(ctx, `UPDATE scoreboard_entries
						SET historical_hidden = TRUE, historical_revision = $4::bigint + 1`+
				matches, id, change.WindowID, participant, revision))
		}
		return requireChanged(tx.ExecContext(ctx, `UPDATE scoreboard_entries
					SET historical_score = $5, historical_secondary_score = $6, historical_revision = $4::bigint + 1`+
			matches, id, change.WindowID, participant, revision, change.Score.Score, change.Score.Secondary))
	}
	if err := lockScoreboardParticipant(ctx, tx, board, participant, change.WindowID); err != nil {
		return err
	}
	// Hiding keeps the submission count. Correcting replaces the score
	// directly and leaves the configured rule for gameplay submissions.
	const matches = ` WHERE board_id = $1 AND window_id = $2 AND participant_id = $3 AND revision = $4 AND active = TRUE`
	if change.Score == nil {
		return requireChanged(tx.ExecContext(ctx, `UPDATE scoreboard_entries SET active = FALSE, revision = revision + 1`+
			matches, id, change.WindowID, participant, revision))
	}
	return requireChanged(tx.ExecContext(ctx, `UPDATE scoreboard_entries SET score = $5, secondary_score = $6, revision = revision + 1`+
		matches, id, change.WindowID, participant, revision, change.Score.Score, change.Score.Secondary))
}

// DeleteRequiredTx removes the exact board in an authorized audit transaction.
func DeleteRequiredTx(ctx context.Context, tx *sql.Tx, id string) error {
	if !ValidID(id) {
		return ErrInvalid
	}
	var deleted string
	err := tx.QueryRowContext(ctx, `DELETE FROM scoreboards WHERE id = $1 RETURNING id`, id).Scan(&deleted)
	if isMissing(err) {
		return ErrNotFound
	}
	return err
}

func requireChanged(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return ErrConflict
	}
	return err
}
