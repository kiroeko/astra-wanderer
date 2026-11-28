package backend

import (
	"context"
	"database/sql"
	"net/http"
	"time"
)

var (
	ErrTournamentFull              = &HTTPError{Status: http.StatusConflict, Code: "tournament_full", Message: "The tournament is full."}
	ErrTournamentAttemptsExhausted = &HTTPError{Status: http.StatusConflict, Code: "tournament_attempts_exhausted",
		Message: "The tournament attempt allowance is exhausted."}
	ErrTournamentEntryDisqualified = &HTTPError{Status: http.StatusConflict, Code: "tournament_entry_disqualified",
		Message: "The entry is disqualified from the tournament."}
)

type TournamentAllowance struct {
	AttemptsUsed  uint64 `json:"attempts_used"`
	MaxAttempts   uint64 `json:"max_attempts"`
	ExtraAttempts uint32 `json:"extra_attempts"`
}

type TournamentRank struct {
	LeaderboardEntry
	TournamentAllowance
}

type TournamentEntry struct {
	TournamentAllowance
	Character    string    `json:"character_id"`
	JoinedAt     time.Time `json:"joined_at"`
	Wins         uint64    `json:"wins"`
	Disqualified bool      `json:"disqualified"`
}

func attemptLimit(base, extra uint32) uint64 {
	if base == 0 {
		return 0
	}
	return uint64(base) + uint64(extra)
}

type tournamentAttemptTarget struct {
	id          string
	maxAttempts uint32
}

func consumeTournamentAttempt(ctx context.Context, tx *sql.Tx, target tournamentAttemptTarget,
	character string, occurred time.Time, won bool) (bool, error) {
	result, err := tx.ExecContext(ctx, `UPDATE tournament_entries SET attempts_used = attempts_used + 1,
		wins = wins + CASE WHEN $1 THEN 1 ELSE 0 END, revision = revision + 1
		WHERE tournament_id = $2 AND character_id = $3 AND joined_at <= $4 AND NOT disqualified
		AND attempts_used < 18446744073709551615
		AND ($5::bigint = 0 OR attempts_used < $5 + extra_attempts)`, won, target.id, character, occurred, target.maxAttempts)
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	return changed == 1, err
}

func (s *Store) tournamentEntry(ctx context.Context, tournament, account, character string) (TournamentEntry, error) {
	if !ValidKey(tournament, 64) || !ValidKey(character, 64) {
		return TournamentEntry{}, ErrInvalid
	}
	if err := s.ownsCharacter(ctx, account, character); err != nil {
		return TournamentEntry{}, err
	}
	entry := TournamentEntry{Character: character}
	var base uint32
	err := s.db.QueryRowContext(ctx, `SELECT e.joined_at, e.wins, e.attempts_used, e.extra_attempts, t.max_attempts, e.disqualified
		FROM tournament_entries e JOIN tournaments t ON e.tournament_id = t.id WHERE e.tournament_id = $1 AND e.character_id = $2`,
		tournament, character).Scan(&entry.JoinedAt, &entry.Wins, &entry.AttemptsUsed, &entry.ExtraAttempts, &base, &entry.Disqualified)
	if IsMissing(err) {
		return TournamentEntry{}, ErrNotFound
	}
	entry.MaxAttempts = attemptLimit(base, entry.ExtraAttempts)
	return entry, err
}

// RecordTournamentAttempt records a trusted authority's result during an open
// instance. A zero-score attempt still uses one allowance. If a game delivers
// a win through RoomReward, that result already uses its tournament allowance.
func (s *Store) RecordTournamentAttempt(ctx context.Context, tournament, character, request string, won bool) (TournamentAllowance, error) {
	action := "attempt"
	if won {
		action = "win"
	}
	return s.changeTournamentAllowance(ctx, tournament, character, request, action, 1, "")
}

// GrantTournamentAttempts grants extra attempts to a joined character in an
// open instance with a finite allowance. A repeated request returns its receipt.
func (s *Store) GrantTournamentAttempts(ctx context.Context, tournament, character, request string, amount uint32) (TournamentAllowance, error) {
	return s.changeTournamentAllowance(ctx, tournament, character, request, "grant", amount, "")
}

func (s *Store) changeTournamentAllowance(ctx context.Context, tournament, character, request, action string, amount uint32,
	operator string) (TournamentAllowance, error) {
	if !ValidKey(tournament, 64) || !ValidKey(character, 64) || !ValidKey(request, 96) || amount == 0 {
		return TournamentAllowance{}, ErrInvalid
	}
	return InTx(ctx, s, func(tx *sql.Tx) (TournamentAllowance, error) {
		instance, err := scanTournament(tx.QueryRowContext(ctx, `SELECT `+tournamentColumns+`
			FROM tournaments WHERE id = $1 FOR SHARE`, tournament))
		if err != nil {
			return TournamentAllowance{}, err
		}
		var entry TournamentAllowance
		var disqualified bool
		if err := tx.QueryRowContext(ctx, `SELECT attempts_used, extra_attempts, disqualified FROM tournament_entries
			WHERE tournament_id = $1 AND character_id = $2 FOR UPDATE`, tournament, character).
			Scan(&entry.AttemptsUsed, &entry.ExtraAttempts, &disqualified); err != nil {
			if IsMissing(err) {
				return TournamentAllowance{}, ErrNotFound
			}
			return TournamentAllowance{}, err
		}
		var previous TournamentAllowance
		var previousAction string
		var previousAmount uint32
		err = tx.QueryRowContext(ctx, `SELECT action, amount, attempts_used, max_attempts, extra_attempts FROM tournament_entry_operations
			WHERE tournament_id = $1 AND character_id = $2 AND request_key = $3`, tournament, character, request).
			Scan(&previousAction, &previousAmount, &previous.AttemptsUsed, &previous.MaxAttempts, &previous.ExtraAttempts)
		if err == nil {
			if previousAction != action || previousAmount != amount {
				return TournamentAllowance{}, ErrConflict
			}
			return previous, nil
		}
		if !IsMissing(err) {
			return TournamentAllowance{}, err
		}
		if instance.CanceledAt != nil {
			return TournamentAllowance{}, ErrTournamentCanceled
		}
		var now time.Time
		if err := tx.QueryRowContext(ctx, `SELECT statement_timestamp()`).Scan(&now); err != nil {
			return TournamentAllowance{}, err
		}
		if instance.SettledAt != nil || now.Before(instance.StartsAt) || !now.Before(instance.EndsAt) {
			return TournamentAllowance{}, ErrConflict
		}
		if disqualified {
			return TournamentAllowance{}, ErrTournamentEntryDisqualified
		}
		if action == "grant" {
			if instance.MaxAttempts == 0 || amount > ^uint32(0)-entry.ExtraAttempts {
				return TournamentAllowance{}, ErrInvalid
			}
			entry.ExtraAttempts += amount
			if _, err := tx.ExecContext(ctx, `UPDATE tournament_entries SET extra_attempts = $1, revision = revision + 1
				WHERE tournament_id = $2 AND character_id = $3`,
				entry.ExtraAttempts, tournament, character); err != nil {
				return TournamentAllowance{}, err
			}
		} else {
			target := tournamentAttemptTarget{id: tournament, maxAttempts: instance.MaxAttempts}
			consumed, err := consumeTournamentAttempt(ctx, tx, target, character, now, action == "win")
			if err != nil {
				return TournamentAllowance{}, err
			}
			if !consumed {
				return TournamentAllowance{}, ErrTournamentAttemptsExhausted
			}
			entry.AttemptsUsed++
		}
		entry.MaxAttempts = attemptLimit(instance.MaxAttempts, entry.ExtraAttempts)
		if _, err := tx.ExecContext(ctx, `INSERT INTO tournament_entry_operations
			(tournament_id, character_id, request_key, action, amount, attempts_used, max_attempts, extra_attempts)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, tournament, character, request, action, amount,
			entry.AttemptsUsed, entry.MaxAttempts, entry.ExtraAttempts); err != nil {
			return TournamentAllowance{}, err
		}
		if operator != "" {
			if _, err := tx.ExecContext(ctx, `INSERT INTO audit_log (actor_id, action, target, outcome, details, completed_at)
				VALUES ($1, 'grant_tournament_attempts', $2, 'success', jsonb_build_object('character_id', $3::text, 'request_id', $4::text, 'amount', $5::bigint), statement_timestamp())`,
				operator, tournament, character, request, amount); err != nil {
				return TournamentAllowance{}, err
			}
		}
		return entry, nil
	})
}

func (a *API) registerTournamentAttemptRoutes() {
	a.Protect("GET /v1/tournaments/{id}/entries", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		entry, err := a.store.tournamentEntry(r.Context(), r.PathValue("id"), user.ID, r.URL.Query().Get("character_id"))
		return Respond(w, entry, err)
	})
	a.operator("POST /v1/admin/tournaments/{id}/attempts", "tournaments.write", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input struct {
			Character string `json:"character_id"`
			Request   string `json:"request_id"`
			Amount    uint32 `json:"amount"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		allowance, err := a.store.changeTournamentAllowance(r.Context(), r.PathValue("id"), input.Character,
			input.Request, "grant", input.Amount, user.ID)
		return Respond(w, allowance, err)
	})
}
