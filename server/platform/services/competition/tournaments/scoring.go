package tournaments

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
)

var ErrAttemptsExhausted = errors.New("The tournament attempt allowance is exhausted.")

type ScoreSubmission struct {
	scoring.Value
	Allowance
	Applied bool `json:"applied"`
}

// SubmitScore consumes one attempt in a joined, open score-mode
// instance. Replaying a successful request returns its original score and
// allowance even after settlement or cancellation.
func (s Repository) SubmitScore(ctx context.Context, tournament, character, request string, value scoring.Value) (ScoreSubmission, error) {
	if !scoring.Valid(value.Score) || !scoring.Valid(value.Secondary) {
		return ScoreSubmission{}, ErrInvalid
	}
	receipt, err := s.mutateEntry(ctx, tournament, character, request, tournamentEntryMutation{Action: "score", Score: value})
	if err != nil {
		return ScoreSubmission{}, err
	}
	if receipt.Score == nil {
		return ScoreSubmission{}, errors.New("missing tournament score receipt")
	}
	return ScoreSubmission{Value: *receipt.Score, Allowance: receipt.Allowance, Applied: receipt.Applied}, nil
}

// DeleteScore removes a joined character's score in an open
// score-mode instance. The registration and attempts already used remain.
func (s Repository) DeleteScore(ctx context.Context, tournament, character, request string) (bool, error) {
	receipt, err := s.mutateEntry(ctx, tournament, character, request, tournamentEntryMutation{Action: "delete-score"})
	return receipt.Removed, err
}

// RecordAttempt consumes one attempt in an open instance. The room result
// coordinator already records wins delivered through its own durable receipt.
func (s Repository) RecordAttempt(ctx context.Context, tournament, character, request string, won bool) (Allowance, error) {
	action := "attempt"
	if won {
		action = "win"
	}
	result, err := s.mutateEntry(ctx, tournament, character, request, tournamentEntryMutation{Action: action, Amount: 1})
	return result.Allowance, err
}

// GrantAttempts adds attempts to a joined character with a finite allowance.
func (s Repository) GrantAttempts(ctx context.Context, tournament, character, request string, amount uint32) (Allowance, error) {
	return inTx(ctx, s.db, func(tx *sql.Tx) (Allowance, error) {
		allowance, _, err := GrantAttemptsTx(ctx, tx, tournament, character, request, amount)
		return allowance, err
	})
}

// GrantAttemptsTx reports whether the new grant should be audited by the caller.
func GrantAttemptsTx(ctx context.Context, tx *sql.Tx, tournament, character, request string, amount uint32) (Allowance, bool, error) {
	if amount == 0 {
		return Allowance{}, false, ErrInvalid
	}
	receipt, fresh, err := mutateEntryTx(ctx, tx, tournament, character, request, tournamentEntryMutation{Action: "grant", Amount: amount})
	return receipt.Allowance, fresh, err
}

type tournamentEntryMutation struct {
	Action string
	Amount uint32
	Score  scoring.Value
}

type tournamentEntryReceipt struct {
	Allowance
	Score   *scoring.Value `json:"value,omitempty"`
	Applied bool           `json:"applied,omitempty"`
	Removed bool           `json:"removed,omitempty"`
}

func (s Repository) mutateEntry(ctx context.Context, tournament, character, request string, mutation tournamentEntryMutation) (tournamentEntryReceipt, error) {
	return inTx(ctx, s.db, func(tx *sql.Tx) (tournamentEntryReceipt, error) {
		result, _, err := mutateEntryTx(ctx, tx, tournament, character, request, mutation)
		return result, err
	})
}

func mutateEntryTx(ctx context.Context, tx *sql.Tx, tournament, character, request string,
	mutation tournamentEntryMutation) (tournamentEntryReceipt, bool, error) {
	if !keys.Valid(tournament, 64) || !keys.Valid(character, 64) || !keys.Valid(request, 96) {
		return tournamentEntryReceipt{}, false, ErrInvalid
	}
	data, err := json.Marshal(mutation)
	if err != nil {
		return tournamentEntryReceipt{}, false, err
	}
	digest := sha256.Sum256(data)
	// Cancellation, settlement and account purge acquire the instance
	// before any entry or character rows.
	instance, err := LockTx(ctx, tx, tournament, true)
	if err != nil {
		return tournamentEntryReceipt{}, false, err
	}
	var entry Entry
	var score, secondary *int64
	err = tx.QueryRowContext(ctx, `SELECT attempts_used, extra_attempts, disqualified, score, secondary_score
			FROM tournament_entries WHERE tournament_id = $1 AND character_id = $2 FOR UPDATE`, tournament, character).
		Scan(&entry.AttemptsUsed, &entry.ExtraAttempts, &entry.Disqualified, &score, &secondary)
	if isMissing(err) {
		return tournamentEntryReceipt{}, false, ErrNotFound
	}
	if err != nil {
		return tournamentEntryReceipt{}, false, err
	}

	var previous, response []byte
	err = tx.QueryRowContext(ctx, `SELECT payload_hash, response_data FROM tournament_entry_operations
			WHERE tournament_id = $1 AND character_id = $2 AND request_key = $3`, tournament, character, request).
		Scan(&previous, &response)
	if err == nil {
		if !bytes.Equal(previous, digest[:]) {
			return tournamentEntryReceipt{}, false, ErrConflict
		}
		var receipt tournamentEntryReceipt
		err := json.Unmarshal(response, &receipt)
		return receipt, false, err
	}
	if !isMissing(err) {
		return tournamentEntryReceipt{}, false, err
	}

	now, err := RequireOpenTx(ctx, tx, instance)
	if err != nil {
		return tournamentEntryReceipt{}, false, err
	}
	if entry.Disqualified {
		return tournamentEntryReceipt{}, false, ErrEntryDisqualified
	}
	entry.Value = scoring.OptionalValue(score, secondary)
	result, err := applyTournamentEntryMutation(ctx, tx, instance, character, entry, now, mutation)
	if err != nil {
		return tournamentEntryReceipt{}, false, err
	}
	response, err = json.Marshal(result)
	if err != nil {
		return tournamentEntryReceipt{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO tournament_entry_operations
			(tournament_id, character_id, request_key, payload_hash, response_data) VALUES ($1, $2, $3, $4, $5)`,
		tournament, character, request, digest[:], response); err != nil {
		return tournamentEntryReceipt{}, false, err
	}
	return result, true, nil
}

func RequireOpenTx(ctx context.Context, tx *sql.Tx, instance Instance) (time.Time, error) {
	if instance.CanceledAt != nil {
		return time.Time{}, ErrCanceled
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT statement_timestamp()`).Scan(&now); err != nil {
		return time.Time{}, err
	}
	if instance.SettledAt != nil || now.Before(instance.StartsAt) || !now.Before(instance.EndsAt) {
		return time.Time{}, ErrConflict
	}
	return now, nil
}

func applyTournamentEntryMutation(ctx context.Context, tx *sql.Tx, instance Instance, character string, entry Entry,
	now time.Time, mutation tournamentEntryMutation) (tournamentEntryReceipt, error) {
	result := tournamentEntryReceipt{Allowance: entry.Allowance}
	var err error
	switch mutation.Action {
	case "grant":
		if instance.MaxAttempts == 0 || mutation.Amount > ^uint32(0)-entry.ExtraAttempts {
			return tournamentEntryReceipt{}, ErrInvalid
		}
		result.ExtraAttempts += mutation.Amount
		_, err = tx.ExecContext(ctx, `UPDATE tournament_entries SET extra_attempts = $1, revision = revision + 1
			WHERE tournament_id = $2 AND character_id = $3`, result.ExtraAttempts, instance.ID, character)
	case "delete-score":
		if instance.Scoring != Scores {
			return tournamentEntryReceipt{}, ErrInvalid
		}
		if entry.Value != nil {
			_, err = tx.ExecContext(ctx, `UPDATE tournament_entries SET score = NULL, secondary_score = NULL, revision = revision + 1
				WHERE tournament_id = $1 AND character_id = $2`, instance.ID, character)
			result.Removed = true
		}
	case "score", "attempt", "win":
		if mutation.Action == "score" && instance.Scoring != Scores || mutation.Action == "win" && instance.Scoring != Wins {
			return tournamentEntryReceipt{}, ErrInvalid
		}
		var consumed bool
		consumed, err = consumeAttempt(ctx, tx, instance.ID, instance.MaxAttempts,
			character, now, mutation.Action == "win")
		if err != nil {
			return tournamentEntryReceipt{}, err
		}
		if !consumed {
			return tournamentEntryReceipt{}, ErrAttemptsExhausted
		}
		result.AttemptsUsed++
		if mutation.Action == "score" {
			var previous scoring.Value
			if entry.Value != nil {
				previous = *entry.Value
			}
			var current scoring.Value
			current, result.Applied, err = scoring.Apply(instance.Order, instance.Rule, previous, mutation.Score, entry.Value != nil)
			if err != nil {
				return tournamentEntryReceipt{}, scoreError(err)
			}
			result.Score = &current
			if result.Applied {
				_, err = tx.ExecContext(ctx, `UPDATE tournament_entries SET score = $1, secondary_score = $2
					WHERE tournament_id = $3 AND character_id = $4`, current.Score, current.Secondary, instance.ID, character)
			}
		}
	default:
		return tournamentEntryReceipt{}, ErrInvalid
	}
	result.MaxAttempts = AttemptLimit(instance.MaxAttempts, result.ExtraAttempts)
	return result, err
}
