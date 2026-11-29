package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
)

func scorePair(score, secondary *int64) *scoring.Value {
	if score == nil || secondary == nil {
		return nil
	}
	return &scoring.Value{Score: *score, Secondary: *secondary}
}

type TournamentScoreSubmission struct {
	scoring.Value
	TournamentAllowance
	Applied bool `json:"applied"`
}

// SubmitTournamentScore consumes one attempt in a joined, open score-mode
// instance. Replaying a successful request returns its original score and
// allowance even after settlement or cancellation.
func (s *Store) SubmitTournamentScore(ctx context.Context, tournament, character, request string, value scoring.Value) (TournamentScoreSubmission, error) {
	if !scoring.Valid(value.Score) || !scoring.Valid(value.Secondary) {
		return TournamentScoreSubmission{}, ErrInvalid
	}
	receipt, err := s.mutateTournamentEntry(ctx, tournament, character, request, "", tournamentEntryMutation{Action: "score", Score: value})
	if err != nil {
		return TournamentScoreSubmission{}, err
	}
	if receipt.Score == nil {
		return TournamentScoreSubmission{}, errors.New("missing tournament score receipt")
	}
	return TournamentScoreSubmission{Value: *receipt.Score, TournamentAllowance: receipt.TournamentAllowance, Applied: receipt.Applied}, nil
}

// DeleteTournamentScore removes a joined character's score in an open
// score-mode instance. The registration and attempts already used remain.
func (s *Store) DeleteTournamentScore(ctx context.Context, tournament, character, request string) (bool, error) {
	receipt, err := s.mutateTournamentEntry(ctx, tournament, character, request, "", tournamentEntryMutation{Action: "delete-score"})
	return receipt.Removed, err
}

type tournamentEntryMutation struct {
	Action string
	Amount uint32
	Score  scoring.Value
}

type tournamentEntryReceipt struct {
	TournamentAllowance
	Score   *scoring.Value `json:"value,omitempty"`
	Applied bool           `json:"applied,omitempty"`
	Removed bool           `json:"removed,omitempty"`
}

func (s *Store) mutateTournamentEntry(ctx context.Context, tournament, character, request, operator string,
	mutation tournamentEntryMutation) (tournamentEntryReceipt, error) {
	if !ValidKey(tournament, 64) || !ValidKey(character, 64) || !ValidKey(request, 96) {
		return tournamentEntryReceipt{}, ErrInvalid
	}
	data, err := json.Marshal(mutation)
	if err != nil {
		return tournamentEntryReceipt{}, err
	}
	digest := sha256.Sum256(data)
	return InTx(ctx, s, func(tx *sql.Tx) (tournamentEntryReceipt, error) {
		// Cancellation, settlement and account purge acquire the instance
		// before any entry or character rows.
		instance, err := tournaments.LockTx(ctx, tx, tournament, true)
		if err != nil {
			return tournamentEntryReceipt{}, err
		}
		var entry TournamentEntry
		var score, secondary *int64
		err = tx.QueryRowContext(ctx, `SELECT attempts_used, extra_attempts, disqualified, score, secondary_score
			FROM tournament_entries WHERE tournament_id = $1 AND character_id = $2 FOR UPDATE`, tournament, character).
			Scan(&entry.AttemptsUsed, &entry.ExtraAttempts, &entry.Disqualified, &score, &secondary)
		if IsMissing(err) {
			return tournamentEntryReceipt{}, ErrNotFound
		}
		if err != nil {
			return tournamentEntryReceipt{}, err
		}

		var previous, response []byte
		err = tx.QueryRowContext(ctx, `SELECT payload_hash, response_data FROM tournament_entry_operations
			WHERE tournament_id = $1 AND character_id = $2 AND request_key = $3`, tournament, character, request).
			Scan(&previous, &response)
		if err == nil {
			if !bytes.Equal(previous, digest[:]) {
				return tournamentEntryReceipt{}, ErrConflict
			}
			var receipt tournamentEntryReceipt
			err := json.Unmarshal(response, &receipt)
			return receipt, err
		}
		if !IsMissing(err) {
			return tournamentEntryReceipt{}, err
		}

		now, err := requireOpenTournament(ctx, tx, instance)
		if err != nil {
			return tournamentEntryReceipt{}, err
		}
		if entry.Disqualified {
			return tournamentEntryReceipt{}, tournaments.ErrEntryDisqualified
		}
		entry.Value = scorePair(score, secondary)
		result, err := applyTournamentEntryMutation(ctx, tx, instance, character, entry, now, mutation)
		if err != nil {
			return tournamentEntryReceipt{}, err
		}
		response, err = json.Marshal(result)
		if err != nil {
			return tournamentEntryReceipt{}, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO tournament_entry_operations
			(tournament_id, character_id, request_key, payload_hash, response_data) VALUES ($1, $2, $3, $4, $5)`,
			tournament, character, request, digest[:], response); err != nil {
			return tournamentEntryReceipt{}, err
		}
		if operator != "" {
			_, err = tx.ExecContext(ctx, `INSERT INTO audit_log (actor_id, action, target, outcome, details, completed_at)
				VALUES ($1, 'grant_tournament_attempts', $2, 'success', jsonb_build_object('character_id', $3::text, 'request_id', $4::text, 'amount', $5::bigint), statement_timestamp())`,
				operator, tournament, character, request, mutation.Amount)
		}
		return result, err
	})
}

func requireOpenTournament(ctx context.Context, tx *sql.Tx, instance tournaments.Instance) (time.Time, error) {
	if instance.CanceledAt != nil {
		return time.Time{}, tournaments.ErrCanceled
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

func applyTournamentEntryMutation(ctx context.Context, tx *sql.Tx, instance tournaments.Instance, character string, entry TournamentEntry,
	now time.Time, mutation tournamentEntryMutation) (tournamentEntryReceipt, error) {
	result := tournamentEntryReceipt{TournamentAllowance: entry.TournamentAllowance}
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
		if instance.Scoring != tournaments.Scores {
			return tournamentEntryReceipt{}, ErrInvalid
		}
		if entry.Value != nil {
			_, err = tx.ExecContext(ctx, `UPDATE tournament_entries SET score = NULL, secondary_score = NULL, revision = revision + 1
				WHERE tournament_id = $1 AND character_id = $2`, instance.ID, character)
			result.Removed = true
		}
	case "score", "attempt", "win":
		if mutation.Action == "score" && instance.Scoring != tournaments.Scores || mutation.Action == "win" && instance.Scoring != tournaments.Wins {
			return tournamentEntryReceipt{}, ErrInvalid
		}
		var consumed bool
		consumed, err = consumeTournamentAttempt(ctx, tx, tournamentAttemptTarget{id: instance.ID, maxAttempts: instance.MaxAttempts},
			character, now, mutation.Action == "win")
		if err != nil {
			return tournamentEntryReceipt{}, err
		}
		if !consumed {
			return tournamentEntryReceipt{}, ErrTournamentAttemptsExhausted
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
				return tournamentEntryReceipt{}, scoreServiceError(err)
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
	result.MaxAttempts = attemptLimit(instance.MaxAttempts, result.ExtraAttempts)
	return result, err
}
