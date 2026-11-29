package backend

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
)

func (s *Store) createTournament(ctx context.Context, operator string, input tournaments.Schedule) (tournaments.Instance, error) {
	return InTx(ctx, s, func(tx *sql.Tx) (tournaments.Instance, error) {
		event, err := tournaments.CreateTx(ctx, tx, input)
		if err != nil {
			return tournaments.Instance{}, err
		}
		return event, writeCompletedAudit(ctx, tx, operator, "create_tournament", event.ID, map[string]string{
			"mode": event.Mode, "name": event.Name,
		})
	})
}

func (s *Store) enterTournament(ctx context.Context, tournament, account, character string) error {
	if !ValidKey(tournament, 64) || !ValidKey(character, 64) {
		return ErrInvalid
	}
	if err := s.ownsCharacter(ctx, account, character); err != nil {
		return err
	}
	return s.Tournaments.Enter(ctx, tournament, character)
}

func tournamentRanks(ctx context.Context, reader economyReader, tournament string, maxAttempts uint32, limit int) ([]TournamentRank, error) {
	// Lifecycle deliveries may run after the operator edits the public board.
	rows, err := reader.QueryContext(ctx, `SELECT e.character_id, c.name, e.wins, e.attempts_used, e.extra_attempts,
		e.score, e.secondary_score, e.rank_primary::text, e.rank_secondary
		FROM tournament_entries e JOIN characters c ON c.id = e.character_id WHERE e.tournament_id = $1 AND e.ranked
		ORDER BY e.rank_primary, e.rank_secondary, e.character_id LIMIT $2`, tournament, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make([]TournamentRank, 0)
	for rows.Next() {
		entry, err := scanTournamentRank(rows, maxAttempts, false)
		if err != nil {
			return nil, err
		}
		entry.Rank = uint64(len(entries) + 1)
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func scanTournamentRank(row rowScanner, maxAttempts uint32, withRank bool) (TournamentRank, error) {
	var entry TournamentRank
	var score, secondary *int64
	fields := []any{&entry.Character, &entry.Name, &entry.Wins, &entry.AttemptsUsed, &entry.ExtraAttempts,
		&score, &secondary, &entry.position.primary, &entry.position.secondary}
	if withRank {
		fields = append(fields, &entry.Rank)
	}
	err := row.Scan(fields...)
	entry.Value = scorePair(score, secondary)
	entry.MaxAttempts = attemptLimit(maxAttempts, entry.ExtraAttempts)
	return entry, err
}

// Scoring and settlement both lock the tournament before its characters.
func eligibleTournaments(ctx context.Context, tx *sql.Tx, mode string, occurredAt time.Time) ([]tournamentAttemptTarget, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, max_attempts FROM tournaments WHERE mode_key = $1 AND starts_at <= $2 AND ends_at > $3
		AND scoring = 'wins' AND settled_at IS NULL AND canceled_at IS NULL ORDER BY id FOR SHARE`, mode, occurredAt, occurredAt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var targets []tournamentAttemptTarget
	for rows.Next() {
		var target tournamentAttemptTarget
		if err := rows.Scan(&target.id, &target.maxAttempts); err != nil {
			return nil, err
		}
		targets = append(targets, target)
	}
	return targets, rows.Err()
}

func (s *Store) settleTournaments(ctx context.Context) error {
	materialization := s.Tournaments.MaterializeDueSeries(ctx)
	ids, err := s.Tournaments.ClaimDueSettlements(ctx)
	if err != nil {
		return errors.Join(materialization, err)
	}
	for _, id := range ids {
		err = errors.Join(err, s.settleTournament(ctx, id))
	}
	return errors.Join(materialization, err, s.Tournaments.EnqueueDueOpenings(ctx))
}

func (s *Store) settleTournament(ctx context.Context, id string) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		t, err := tournaments.LockDueSettlementTx(ctx, tx, id)
		if err != nil || t.SettledAt != nil || t.CanceledAt != nil {
			return struct{}{}, err
		}
		if t.Scoring == tournaments.Wins {
			var pending bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM reward_outbox o
				LEFT JOIN room_reward_results r ON r.id = o.result_id WHERE o.mode_key = $1 AND o.count_win = TRUE
				AND o.occurred_at >= $2 AND o.occurred_at < $3 AND r.score_committed_at IS NULL)`,
				t.Mode, t.StartsAt, t.EndsAt).Scan(&pending); err != nil || pending {
				return struct{}{}, err
			}
		}
		winner, err := tournaments.WinnerTx(ctx, tx, id)
		if err != nil {
			return struct{}{}, err
		}
		if winner != "" {
			if err := stageTournamentPayout(ctx, tx, t, winner); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, tournaments.CompleteSettlementTx(ctx, tx, t, winner)
	})
	return err
}

func (a *API) registerTournamentRoutes() {
	a.registerTournamentCancellationRoute()
	a.registerTournamentSeriesRoutes()
	a.registerTournamentAttemptRoutes()
	a.Protect("GET /v1/tournaments", a.listPlayerTournaments)
	a.operator("GET /v1/admin/tournaments", "tournaments.read", a.listOperatorTournaments)
	a.operator("GET /v1/admin/tournaments/{id}", "tournaments.read", a.getOperatorTournament)
	a.Protect("GET /v1/tournaments/{id}/leaderboard", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		limit, err := leaderboardLimit(r, 100)
		if err != nil {
			return err
		}
		scope := RankScopeHookInput{Resource: r.PathValue("id")}
		page, err := runRankPageREST(a, r, user, "tournaments.ranks", scope, r.URL.Query().Get("cursor"), limit,
			func(ctx context.Context, projected PageHookInput) (TournamentRankPage, error) {
				return a.store.TournamentBoard(ctx, scope.Resource, projected.Cursor, projected.Limit)
			})
		return Respond(w, page, err)
	})
	a.Protect("POST /v1/tournaments/{id}/leaderboard/lookup", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		characters, err := readRankLookup(w, r)
		if err != nil {
			return err
		}
		scope := RankScopeHookInput{Resource: r.PathValue("id")}
		page, err := runRankLookupREST(a, r, user, "tournaments.lookup", scope, characters,
			func(ctx context.Context, projected []string) (TournamentRankPage, error) {
				entries, err := a.store.LookupTournamentRanks(ctx, scope.Resource, projected)
				return TournamentRankPage{Ranks: entries}, err
			})
		return Respond(w, page, err)
	})
	a.Protect("GET /v1/tournaments/{id}/leaderboard/around/{character}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		limit, err := leaderboardLimit(r, 11)
		if err != nil {
			return err
		}
		scope := RankScopeHookInput{Resource: r.PathValue("id"), Character: r.PathValue("character")}
		page, err := runRankPageREST(a, r, user, "tournaments.around", scope, r.URL.Query().Get("cursor"), limit,
			func(ctx context.Context, projected PageHookInput) (TournamentRankPage, error) {
				return a.store.tournamentBoardAround(ctx, scope.Resource, scope.Character, projected.Cursor, projected.Limit)
			})
		return Respond(w, page, err)
	})
	a.Protect("POST /v1/tournaments/{id}/entries", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input struct {
			Character string `json:"character_id"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		scope := RankScopeHookInput{Resource: r.PathValue("id"), Character: input.Character}
		return emptyResponse(w, runGameRESTEmpty(a, r, user, "tournaments.join", scope,
			func(ctx context.Context, projected RankScopeHookInput) error {
				if projected != scope {
					return ErrInvalid
				}
				return a.store.enterTournament(ctx, scope.Resource, user.ID, scope.Character)
			}))
	})
	a.operator("POST /v1/admin/tournaments", "tournaments.write", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input tournaments.Schedule
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		mode, exists := a.rooms.modes[input.Mode]
		if !exists || input.Scoring != tournaments.Scores && !mode.Ranked {
			return ErrInvalid
		}
		created, err := a.store.createTournament(r.Context(), user.ID, input)
		return Respond(w, created, err)
	})
}
